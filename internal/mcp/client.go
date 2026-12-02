package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const (
	defaultStartupTimeout = 5 * time.Second
	defaultPollInterval   = 100 * time.Millisecond
	defaultRequestTimeout = 30 * time.Second
	defaultHealthTimeout  = 1500 * time.Millisecond
)

// ServerInfo mirrors <appDataDir>/server.json written by the HexNote daemon.
type ServerInfo struct {
	Port    int    `json:"port"`
	Token   string `json:"token"`
	PID     int    `json:"pid"`
	Version string `json:"version,omitempty"`
}

// UEInstance describes a connected Unreal Editor instance returned by /api/ue/instances.
type UEInstance struct {
	ProjectName            string `json:"projectName"`
	UProjectPath           string `json:"uprojectPath,omitempty"`
	Port                   int    `json:"port,omitempty"`
	PID                    int    `json:"pid,omitempty"`
	EngineVersion          string `json:"engineVersion,omitempty"`
	WorkspaceDriveFolderID string `json:"workspaceDriveFolderId,omitempty"`
}

// ConflictError is returned when the HexNote daemon rejects a write or publish
// due to an optimistic-locking hash mismatch or a newer Google Drive revision.
type ConflictError struct {
	StatusCode int
	Message    string
	Conflict   json.RawMessage
}

func (e *ConflictError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return "conflict"
}

// DaemonClient communicates with the local HexNote HTTP daemon and auto-spawns
// it in --headless mode if it is not yet running.
type DaemonClient struct {
	appDataDir     string
	httpClient     *http.Client
	healthClient   *http.Client
	startupTimeout time.Duration
	pollInterval   time.Duration
	spawnFn        func() error

	mu   sync.Mutex
	info *ServerInfo
}

// NewDaemonClient constructs a DaemonClient targeting <appDataDir>/server.json.
func NewDaemonClient(appDataDir string) *DaemonClient {
	c := &DaemonClient{
		appDataDir:     appDataDir,
		httpClient:     &http.Client{Timeout: defaultRequestTimeout},
		healthClient:   &http.Client{Timeout: defaultHealthTimeout},
		startupTimeout: defaultStartupTimeout,
		pollInterval:   defaultPollInterval,
	}
	c.spawnFn = c.defaultSpawnHeadless
	return c
}

func (c *DaemonClient) serverJSONPath() string {
	return filepath.Join(c.appDataDir, "server.json")
}

func (c *DaemonClient) readServerInfo() (*ServerInfo, error) {
	data, err := os.ReadFile(c.serverJSONPath())
	if err != nil {
		return nil, err
	}
	var info ServerInfo
	if err := json.Unmarshal(data, &info); err != nil {
		return nil, fmt.Errorf("parse server.json: %w", err)
	}
	if info.Port <= 0 || info.Port > 65535 || strings.TrimSpace(info.Token) == "" {
		return nil, errors.New("incomplete server.json")
	}
	return &info, nil
}

func (c *DaemonClient) checkHealth(ctx context.Context, port int) bool {
	if port <= 0 {
		return false
	}
	reqCtx, cancel := context.WithTimeout(ctx, defaultHealthTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, fmt.Sprintf("http://127.0.0.1:%d/api/health", port), nil)
	if err != nil {
		return false
	}
	resp, err := c.healthClient.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return false
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return false
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return false
	}
	var health struct {
		OK *bool `json:"ok"`
	}
	if err := json.Unmarshal(body, &health); err != nil {
		return false
	}
	return health.OK != nil && *health.OK
}

func (c *DaemonClient) defaultSpawnHeadless() error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locate hexnote executable: %w", err)
	}
	cmd := exec.Command(exe, "--headless")
	configureDetachedProcess(cmd)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("spawn %s --headless: %w", exe, err)
	}
	// Release the OS process handle so the headless daemon outlives this call cleanly.
	if cmd.Process != nil {
		_ = cmd.Process.Release()
	}
	return nil
}

// EnsureDaemon discovers a running HexNote daemon via server.json + /api/health,
// spawning `<self> --headless` and polling up to startupTimeout if needed.
func (c *DaemonClient) EnsureDaemon(ctx context.Context) (*ServerInfo, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.info != nil && c.checkHealth(ctx, c.info.Port) {
		infoCopy := *c.info
		return &infoCopy, nil
	}

	if info, err := c.readServerInfo(); err == nil && c.checkHealth(ctx, info.Port) {
		c.info = info
		infoCopy := *info
		return &infoCopy, nil
	}

	// Daemon is not running (missing/stale server.json or /api/health failed).
	c.info = nil
	if c.spawnFn == nil {
		return nil, errors.New("HexNote daemon is not running and auto-spawn is disabled")
	}
	if err := c.spawnFn(); err != nil {
		return nil, fmt.Errorf("HexNote daemon is not running and failed to start: %w", err)
	}

	deadline := time.Now().Add(c.startupTimeout)
	ticker := time.NewTicker(c.pollInterval)
	defer ticker.Stop()

	for {
		if info, err := c.readServerInfo(); err == nil && c.checkHealth(ctx, info.Port) {
			c.info = info
			infoCopy := *info
			return &infoCopy, nil
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("HexNote daemon did not become healthy within %s (checked %s)", c.startupTimeout, c.serverJSONPath())
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
		}
	}
}

func (c *DaemonClient) invalidateCache(stale *ServerInfo) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.info != nil && (stale == nil || (c.info.Port == stale.Port && c.info.Token == stale.Token)) {
		c.info = nil
	}
}

func (c *DaemonClient) doAuthorized(ctx context.Context, method, path string, bodyBytes []byte) ([]byte, int, error) {
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		info, err := c.EnsureDaemon(ctx)
		if err != nil {
			return nil, 0, err
		}

		var bodyReader io.Reader
		if bodyBytes != nil {
			bodyReader = bytes.NewReader(bodyBytes)
		}
		endpointURL := fmt.Sprintf("http://127.0.0.1:%d%s", info.Port, path)
		req, err := http.NewRequestWithContext(ctx, method, endpointURL, bodyReader)
		if err != nil {
			return nil, 0, err
		}
		req.Header.Set("Authorization", "Bearer "+info.Token)
		if bodyBytes != nil {
			req.Header.Set("Content-Type", "application/json")
		}

		resp, err := c.httpClient.Do(req)
		if err != nil {
			lastErr = err
			c.invalidateCache(info)
			continue
		}

		respBody, readErr := io.ReadAll(resp.Body)
		resp.Body.Close()
		if readErr != nil {
			return nil, resp.StatusCode, readErr
		}

		// If daemon restarted and rotated its token/port, refresh once and retry.
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			c.invalidateCache(info)
			continue
		}

		return respBody, resp.StatusCode, nil
	}
	return nil, 0, fmt.Errorf("request to HexNote daemon %s %s failed: %w", method, path, lastErr)
}

type rpcRequestBody struct {
	Args []any `json:"args"`
}

type rpcResponseBody struct {
	Result   json.RawMessage `json:"result,omitempty"`
	Error    string          `json:"error,omitempty"`
	Conflict json.RawMessage `json:"conflict,omitempty"`
}

// RPC invokes POST /api/rpc/<method> on the local HexNote daemon.
func (c *DaemonClient) RPC(ctx context.Context, method string, args ...any) (json.RawMessage, error) {
	if args == nil {
		args = []any{}
	}
	payload, err := json.Marshal(rpcRequestBody{Args: args})
	if err != nil {
		return nil, fmt.Errorf("marshal rpc args for %s: %w", method, err)
	}

	raw, status, err := c.doAuthorized(ctx, http.MethodPost, "/api/rpc/"+url.PathEscape(method), payload)
	if err != nil {
		return nil, err
	}

	var parsed rpcResponseBody
	if len(bytes.TrimSpace(raw)) > 0 {
		if unmarshalErr := json.Unmarshal(raw, &parsed); unmarshalErr != nil {
			if status >= 400 {
				return nil, fmt.Errorf("rpc %s failed (HTTP %d): %s", method, status, strings.TrimSpace(string(raw)))
			}
			return nil, fmt.Errorf("decode rpc %s response: %w", method, unmarshalErr)
		}
	}

	if len(parsed.Conflict) > 0 && string(bytes.TrimSpace(parsed.Conflict)) != "null" {
		return nil, &ConflictError{
			StatusCode: status,
			Message:    parsed.Error,
			Conflict:   parsed.Conflict,
		}
	}
	if status == http.StatusConflict {
		return nil, &ConflictError{
			StatusCode: status,
			Message:    parsed.Error,
			Conflict:   raw,
		}
	}
	if parsed.Error != "" {
		return nil, errors.New(parsed.Error)
	}
	if status >= 400 {
		return nil, fmt.Errorf("rpc %s failed with HTTP %d", method, status)
	}
	return parsed.Result, nil
}

// GetBacklinks calls GET /api/ue/backlinks?target=...&guid=... on the HexNote daemon.
func (c *DaemonClient) GetBacklinks(ctx context.Context, targetPath, targetGUID string) (json.RawMessage, error) {
	q := url.Values{}
	if targetPath != "" {
		q.Set("target", targetPath)
	}
	if targetGUID != "" {
		q.Set("guid", targetGUID)
	}
	path := "/api/ue/backlinks"
	if encoded := q.Encode(); encoded != "" {
		path += "?" + encoded
	}

	raw, status, err := c.doAuthorized(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	if status >= 400 {
		return nil, fmt.Errorf("get backlinks failed (HTTP %d): %s", status, extractErrorText(raw))
	}
	return raw, nil
}

// GetUEInstances calls GET /api/ue/instances on the HexNote daemon.
func (c *DaemonClient) GetUEInstances(ctx context.Context) ([]UEInstance, error) {
	raw, status, err := c.doAuthorized(ctx, http.MethodGet, "/api/ue/instances", nil)
	if err != nil {
		return nil, err
	}
	if status >= 400 {
		return nil, fmt.Errorf("get UE instances failed (HTTP %d): %s", status, extractErrorText(raw))
	}

	// Accept both {"instances":[...]} (canonical #12) and bare [...].
	var wrapped struct {
		Instances []UEInstance `json:"instances"`
	}
	if err := json.Unmarshal(raw, &wrapped); err == nil && wrapped.Instances != nil {
		return wrapped.Instances, nil
	}
	var bare []UEInstance
	if err := json.Unmarshal(raw, &bare); err == nil && bare != nil {
		return bare, nil
	}
	return []UEInstance{}, nil
}

type ueProxyRequest struct {
	Method      string `json:"method"`
	Endpoint    string `json:"endpoint"`
	Body        any    `json:"body,omitempty"`
	ProjectName string `json:"projectName,omitempty"`
}

// UEProxy forwards an HTTP request through the HexNote daemon's /api/ue/proxy
// endpoint to a live Unreal Editor FHttpServerModule instance.
func (c *DaemonClient) UEProxy(ctx context.Context, method, endpoint string, body any, projectName string) (json.RawMessage, int, error) {
	reqBody := ueProxyRequest{
		Method:      method,
		Endpoint:    endpoint,
		Body:        body,
		ProjectName: projectName,
	}
	payload, err := json.Marshal(reqBody)
	if err != nil {
		return nil, 0, fmt.Errorf("marshal ue proxy request: %w", err)
	}

	raw, status, err := c.doAuthorized(ctx, http.MethodPost, "/api/ue/proxy", payload)
	if err != nil {
		return nil, 0, err
	}
	if status == http.StatusServiceUnavailable || status == http.StatusBadGateway {
		return raw, status, fmt.Errorf("Unreal Editor is offline: %s", extractErrorText(raw))
	}
	return json.RawMessage(raw), status, nil
}

func extractErrorText(raw []byte) string {
	var env struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(raw, &env); err == nil && env.Error != "" {
		return env.Error
	}
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return "unknown error"
	}
	return trimmed
}
