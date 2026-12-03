package main

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"hexnote/internal/mcp"
	"hexnote/internal/server"

	"github.com/pkg/browser"
	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/windows"
)

//go:embed all:frontend/dist
var assets embed.FS

// makeImageMiddleware creates an image-serving middleware that:
//  1. Serves images from the local cache if available
//  2. Falls back to downloading from Google Drive if the local file is missing
//     (happens after publish cleans up local copies)
//  3. Re-caches the downloaded file for future requests
func makeImageMiddleware(app *App) assetserver.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Normalize double-slash from older editor versions
			urlPath := strings.Replace(r.URL.Path, "//images/", "/images/", 1)
			if !strings.HasPrefix(urlPath, "/images/") {
				next.ServeHTTP(w, r)
				return
			}

			parts := strings.SplitN(strings.TrimPrefix(urlPath, "/images/"), "/", 2)
			if len(parts) != 2 {
				next.ServeHTTP(w, r)
				return
			}

			wsID := filepath.Base(parts[0])
			filename := filepath.Base(parts[1])
			if wsID != parts[0] || filename != parts[1] || strings.Contains(parts[0], "..") || strings.Contains(parts[1], "..") {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}

			dataDir, err := app.effectiveAppDataDir()
			if err != nil {
				next.ServeHTTP(w, r)
				return
			}

			cacheRoot := filepath.Join(dataDir, "image_cache")
			absCacheRoot, err := filepath.Abs(cacheRoot)
			if err != nil {
				next.ServeHTTP(w, r)
				return
			}

			imgPath := filepath.Join(absCacheRoot, wsID, filename)
			resolved, err := filepath.Abs(imgPath)
			if err != nil || !strings.HasPrefix(resolved, absCacheRoot+string(filepath.Separator)) {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}

			// Serve from local cache if available
			if _, statErr := os.Stat(resolved); statErr == nil {
				http.ServeFile(w, r, resolved)
				return
			}

			// Local file missing — try to download from Drive on-demand
			if data, dlErr := app.DownloadImageForCache(wsID, filename); dlErr == nil && len(data) > 0 {
				// Re-cache locally for future requests
				cacheDir := filepath.Join(absCacheRoot, wsID)
				_ = os.MkdirAll(cacheDir, 0700)
				_ = os.WriteFile(resolved, data, 0644)
				http.ServeFile(w, r, resolved)
				return
			}

			next.ServeHTTP(w, r)
		})
	}
}

// handleOpenURI routes a ue:// or hexnote:// URI to the corresponding running instance.
func handleOpenURI(dataDir, rawURI string) error {
	trimmed := strings.TrimSpace(rawURI)
	lower := strings.ToLower(trimmed)

	switch {
	case strings.HasPrefix(lower, "ue://"):
		inst, err := server.FindUEInstance(dataDir, "", "")
		if err == nil && inst != nil {
			payload, _ := json.Marshal(map[string]string{"uri": trimmed})
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			status, body, _, callErr := server.CallUE(ctx, inst, http.MethodPost, "/ue/navigate", payload)
			if callErr != nil {
				return fmt.Errorf("forward ue:// URI to Unreal Engine: %w", callErr)
			}
			if status < 200 || status >= 300 {
				return fmt.Errorf("Unreal Engine returned HTTP %d: %s", status, strings.TrimSpace(string(body)))
			}
			return nil
		}

		// No live UE instance — fall back to launching the last known .uproject if present
		all, _ := server.ListAllUEInstances(dataDir)
		for _, candidate := range all {
			if candidate.UProjectPath != "" {
				if _, statErr := os.Stat(candidate.UProjectPath); statErr == nil {
					return browser.OpenFile(candidate.UProjectPath)
				}
			}
		}
		return fmt.Errorf("no running Unreal Engine instance found (and no .uproject registered)")

	case strings.HasPrefix(lower, "hexnote://"):
		info, alive := server.CheckExistingServer(dataDir)
		if !alive || info == nil {
			return fmt.Errorf("HexNote is not running")
		}
		u, err := url.Parse(trimmed)
		if err != nil {
			return fmt.Errorf("invalid hexnote:// URI: %w", err)
		}
		q := u.Query()
		driveFileID := q.Get("driveFileId")
		if driveFileID == "" {
			driveFileID = q.Get("driveId")
		}
		payload, _ := json.Marshal(map[string]string{
			"docId":       q.Get("docId"),
			"driveFileId": driveFileID,
			"path":        q.Get("path"),
			"uri":         trimmed,
		})
		req, err := http.NewRequest(http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d/api/ue/open-doc", info.Port), bytes.NewReader(payload))
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+info.Token)
		req.Header.Set("Content-Type", "application/json")

		client := &http.Client{Timeout: 5 * time.Second}
		resp, err := client.Do(req)
		if err != nil {
			return fmt.Errorf("forward hexnote:// URI: %w", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return fmt.Errorf("HexNote returned HTTP %d", resp.StatusCode)
		}
		return nil

	default:
		return fmt.Errorf("unsupported URI scheme in %q (expected ue:// or hexnote://)", rawURI)
	}
}

func main() {
	headless := flag.Bool("headless", false, "Run local HTTP+WS daemon without Wails GUI")
	port := flag.Int("port", 0, "Fixed localhost port for HTTP+WS daemon (0 = ephemeral)")
	mcpMode := flag.Bool("mcp", false, "Run HexNote MCP stdio server")
	openURI := flag.String("open-uri", "", "Forward a ue:// or hexnote:// URI to the running instance and exit")
	flag.Parse()

	dataDir, err := appDataDir()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to resolve HexNote app data directory: %v\n", err)
		os.Exit(1)
	}

	// 1. MCP stdio mode
	if *mcpMode {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		if err := mcp.RunStdio(ctx, dataDir); err != nil {
			fmt.Fprintf(os.Stderr, "HexNote MCP error: %v\n", err)
			os.Exit(1)
		}
		return
	}

	// 2. One-shot URI forwarding mode
	if *openURI != "" {
		if err := handleOpenURI(dataDir, *openURI); err != nil {
			fmt.Fprintf(os.Stderr, "Failed to open URI: %v\n", err)
			os.Exit(1)
		}
		return
	}

	frontendDist, err := fs.Sub(assets, "frontend/dist")
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to load embedded frontend assets: %v\n", err)
		os.Exit(1)
	}

	// 3. Headless HTTP+WS daemon mode (spawned by UE plugin or MCP client)
	if *headless {
		if existing, alive := server.CheckExistingServer(dataDir); alive {
			fmt.Fprintf(os.Stderr, "HexNote daemon already running on 127.0.0.1:%d (pid %d)\n", existing.Port, existing.PID)
			return
		}

		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()

		app := NewApp()
		app.listenPort = *port
		app.assetsFS = frontendDist

		if err := app.startupHeadless(ctx, dataDir); err != nil {
			fmt.Fprintf(os.Stderr, "Failed to start HexNote headless daemon: %v\n", err)
			os.Exit(1)
		}
		info, _ := app.GetServerInfo()
		if info != nil {
			fmt.Fprintf(os.Stderr, "HexNote headless daemon listening on http://127.0.0.1:%d (pid %d)\n", info.Port, info.PID)
		}

		<-ctx.Done()
		app.shutdown(context.Background())
		return
	}

	// 4. Normal Wails GUI mode — avoid double-opening SQLite if another instance is already running
	if existing, alive := server.CheckExistingServer(dataDir); alive {
		target := fmt.Sprintf("http://127.0.0.1:%d/?token=%s", existing.Port, existing.Token)
		fmt.Fprintf(os.Stderr, "HexNote instance already running on 127.0.0.1:%d (pid %d); attaching via browser\n", existing.Port, existing.PID)
		_ = browser.OpenURL(target)
		return
	}

	app := NewApp()
	app.listenPort = *port
	app.assetsFS = frontendDist

	err = wails.Run(&options.App{
		Title:     "HexNote",
		Width:     1280,
		Height:    800,
		MinWidth:  900,
		MinHeight: 600,
		AssetServer: &assetserver.Options{
			Assets:     assets,
			Middleware: assetserver.ChainMiddleware(makeImageMiddleware(app)),
		},
		BackgroundColour: &options.RGBA{R: 255, G: 255, B: 255, A: 1},
		OnStartup:        app.startup,
		OnShutdown:       app.shutdown,
		Windows: &windows.Options{
			WebviewIsTransparent: false,
			WindowIsTranslucent:  false,
		},
		Bind: []interface{}{
			app,
		},
	})

	if err != nil {
		println("Error:", err.Error())
	}
}
