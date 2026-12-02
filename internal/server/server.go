package server

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"hexnote/internal/models"

	"github.com/gorilla/websocket"
)

const authCookieName = "hexnote_token"

// Backend exposes the domain operations needed by /api/ue/* and /images/* without
// introducing a circular dependency on package main.
type Backend interface {
	GetBacklinks(targetPath, targetGUID string) ([]models.BacklinkResult, error)
	ResolveDocument(driveFileID, relPath string) (*models.DocumentWithHash, error)
	GetDocumentWithHash(id string) (*models.DocumentWithHash, error)
	CreateDocumentWithContent(title, parentID, parentPath, content string, isFolder bool, source string) (*models.DocumentWithHash, error)
	RewriteUEReference(oldPath, newPath string) ([]string, error)
	DownloadImageForCache(wsID, filename string) ([]byte, error)
	ActiveWorkspaceDriveFolderID() string
}

// Config configures the local HexNote HTTP + WebSocket daemon server.
type Config struct {
	AppDataDir     string
	Port           int
	Token          string
	Assets         fs.FS
	RPCReceiver    any
	Backend        Backend
	EventBus       *EventBus
	WriteDiscovery bool
}

// Server serves HexNote over strictly loopback HTTP + WebSocket with bearer-token auth.
type Server struct {
	cfg        Config
	token      string
	info       models.ServerInfo
	listener   net.Listener
	httpServer *http.Server

	wsMu    sync.Mutex
	wsConns map[*websocket.Conn]struct{}
}

// New creates a configured Server (call Start to bind and serve).
func New(cfg Config) (*Server, error) {
	token := cfg.Token
	if token == "" {
		var err error
		token, err = GenerateToken()
		if err != nil {
			return nil, err
		}
	}
	if cfg.EventBus == nil {
		cfg.EventBus = NewEventBus()
	}

	s := &Server{
		cfg:     cfg,
		token:   token,
		wsConns: make(map[*websocket.Conn]struct{}),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/health", s.handleHealth)
	mux.HandleFunc("/api/ws", s.handleWS)
	mux.HandleFunc("/api/rpc/", s.handleRPC)
	mux.HandleFunc("/api/ue/backlinks", s.handleUEBacklinks)
	mux.HandleFunc("/api/ue/open-doc", s.handleUEOpenDoc)
	mux.HandleFunc("/api/ue/insert-ref", s.handleUEInsertRef)
	mux.HandleFunc("/api/ue/create-doc-for-ref", s.handleUECreateDocForRef)
	mux.HandleFunc("/api/ue/rewrite-ref", s.handleUERewriteRef)
	mux.HandleFunc("/api/ue/instances", s.handleUEInstances)
	mux.HandleFunc("/api/ue/proxy", s.handleUEProxy)
	mux.HandleFunc("/api/ue/thumbnail", s.handleUEThumbnail)
	mux.HandleFunc("/images/", s.handleImages)
	mux.HandleFunc("/", s.handleStatic)

	s.httpServer = &http.Server{
		Handler:           s.originMiddleware(mux),
		ReadHeaderTimeout: 10 * time.Second,
	}
	return s, nil
}

// Start binds strictly to 127.0.0.1:<port>, writes server.json (if enabled), and begins serving.
func (s *Server) Start() error {
	addr := fmt.Sprintf("127.0.0.1:%d", s.cfg.Port)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", addr, err)
	}
	s.listener = ln

	tcpAddr := ln.Addr().(*net.TCPAddr)
	s.info = models.ServerInfo{
		Port:    tcpAddr.Port,
		Token:   s.token,
		PID:     os.Getpid(),
		Version: ServerProtocolVersion,
	}

	if s.cfg.WriteDiscovery && s.cfg.AppDataDir != "" {
		if err := WriteServerInfo(s.cfg.AppDataDir, s.info); err != nil {
			_ = ln.Close()
			return err
		}
	}

	go func() {
		if err := s.httpServer.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintf(os.Stderr, "HexNote local server error: %v\n", err)
		}
	}()

	return nil
}

// Info returns the live server metadata (port, token, pid, version).
func (s *Server) Info() models.ServerInfo {
	return s.info
}

// Handler returns the root http.Handler (useful for httptest in unit tests).
func (s *Server) Handler() http.Handler {
	return s.httpServer.Handler
}

// Shutdown cleanly closes active WebSockets, stops the HTTP server, and removes server.json.
func (s *Server) Shutdown(ctx context.Context) error {
	s.wsMu.Lock()
	for conn := range s.wsConns {
		_ = conn.Close()
	}
	s.wsConns = make(map[*websocket.Conn]struct{})
	s.wsMu.Unlock()

	err := s.httpServer.Shutdown(ctx)
	if s.cfg.WriteDiscovery && s.cfg.AppDataDir != "" {
		RemoveServerInfo(s.cfg.AppDataDir, s.info.PID)
	}
	return err
}

// === Security Middleware ===

func isAllowedOrigin(origin string) bool {
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
		return host == "127.0.0.1" || host == "localhost" || host == "::1" || host == "wails.localhost"
	case "wails":
		return host == "wails.localhost"
	default:
		return false
	}
}

func (s *Server) originMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" {
			if !isAllowedOrigin(origin) {
				writeJSON(w, http.StatusForbidden, map[string]any{"error": "forbidden origin"})
				return
			}
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
			w.Header().Set("Access-Control-Allow-Credentials", "true")
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
		} else if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) tokenMatches(candidate string) bool {
	if candidate == "" || len(candidate) != len(s.token) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(candidate), []byte(s.token)) == 1
}

func (s *Server) hasValidBearer(r *http.Request) bool {
	auth := r.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "Bearer ") {
		return false
	}
	return s.tokenMatches(strings.TrimSpace(strings.TrimPrefix(auth, "Bearer ")))
}

func (s *Server) hasValidQueryToken(r *http.Request) bool {
	return s.tokenMatches(r.URL.Query().Get("token"))
}

func (s *Server) hasValidCookieToken(r *http.Request) bool {
	c, err := r.Cookie(authCookieName)
	if err != nil {
		return false
	}
	return s.tokenMatches(c.Value)
}

func (s *Server) requireBearer(w http.ResponseWriter, r *http.Request) bool {
	if !s.hasValidBearer(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

// === Health ===

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"pid":     os.Getpid(),
		"version": ServerProtocolVersion,
	})
}

// === WebSocket ===

func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	if !s.hasValidBearer(r) && !s.hasValidQueryToken(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
		return
	}

	upgrader := websocket.Upgrader{
		CheckOrigin: func(req *http.Request) bool {
			return isAllowedOrigin(req.Header.Get("Origin"))
		},
	}

	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}

	s.wsMu.Lock()
	s.wsConns[conn] = struct{}{}
	s.wsMu.Unlock()

	type wsMessage struct {
		Event string `json:"event"`
		Data  any    `json:"data"`
	}

	sendCh := make(chan wsMessage, 128)
	doneCh := make(chan struct{})

	unsub := s.cfg.EventBus.Subscribe(func(event string, data any) {
		select {
		case sendCh <- wsMessage{Event: event, Data: data}:
		default:
			// Drop message for stalled client rather than blocking backend
		}
	})

	defer func() {
		unsub()
		s.wsMu.Lock()
		delete(s.wsConns, conn)
		s.wsMu.Unlock()
		_ = conn.Close()
	}()

	// Writer goroutine
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case msg := <-sendCh:
				_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
				if err := conn.WriteJSON(msg); err != nil {
					_ = conn.Close()
					return
				}
			case <-ticker.C:
				_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
				if err := conn.WriteMessage(websocket.PingMessage, nil); err != nil {
					_ = conn.Close()
					return
				}
			case <-doneCh:
				return
			}
		}
	}()

	// Reader loop to detect client disconnect and process pongs
	conn.SetReadLimit(64 * 1024)
	_ = conn.SetReadDeadline(time.Now().Add(90 * time.Second))
	conn.SetPongHandler(func(string) error {
		return conn.SetReadDeadline(time.Now().Add(90 * time.Second))
	})
	for {
		if _, _, err := conn.ReadMessage(); err != nil {
			close(doneCh)
			return
		}
	}
}

// === RPC ===

func (s *Server) handleRPC(w http.ResponseWriter, r *http.Request) {
	if !s.requireBearer(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}

	method := strings.TrimPrefix(r.URL.Path, "/api/rpc/")
	method = strings.TrimSpace(method)
	if method == "" || strings.Contains(method, "/") {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "unknown RPC method"})
		return
	}

	var req struct {
		Args []json.RawMessage `json:"args"`
	}
	bodyBytes, err := io.ReadAll(io.LimitReader(r.Body, 50*1024*1024))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "failed to read request body"})
		return
	}
	if len(strings.TrimSpace(string(bodyBytes))) > 0 {
		if err := json.Unmarshal(bodyBytes, &req); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": fmt.Sprintf("invalid JSON: %v", err)})
			return
		}
	}

	result, err := DispatchRPC(s.cfg.RPCReceiver, method, req.Args)
	if err != nil {
		var pubConflict *models.PublishConflictError
		if errors.As(err, &pubConflict) {
			writeJSON(w, http.StatusConflict, map[string]any{
				"error":    pubConflict.HumanMessage(),
				"conflict": pubConflict,
			})
			return
		}
		var hashConflict *models.HashConflictError
		if errors.As(err, &hashConflict) {
			writeJSON(w, http.StatusConflict, map[string]any{
				"error":    hashConflict.HumanMessage(),
				"conflict": hashConflict,
			})
			return
		}
		if errors.Is(err, ErrUnknownRPCMethod) {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": err.Error()})
			return
		}
		if errors.Is(err, ErrBadRPCArgs) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{"result": result})
}

// === UE Bridge Endpoints ===

func (s *Server) handleUEBacklinks(w http.ResponseWriter, r *http.Request) {
	if !s.requireBearer(w, r) {
		return
	}
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "GET required"})
		return
	}
	if s.cfg.Backend == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "backend not initialized"})
		return
	}

	q := r.URL.Query()
	target := q.Get("target")
	if target == "" {
		target = q.Get("targetPath")
	}
	guid := q.Get("guid")
	if guid == "" {
		guid = q.Get("targetGuid")
	}

	backlinks, err := s.cfg.Backend.GetBacklinks(target, guid)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if backlinks == nil {
		backlinks = []models.BacklinkResult{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"backlinks": backlinks})
}

func (s *Server) handleUEOpenDoc(w http.ResponseWriter, r *http.Request) {
	if !s.requireBearer(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}
	if s.cfg.Backend == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "backend not initialized"})
		return
	}

	var req struct {
		DocID       string `json:"docId"`
		DriveFileID string `json:"driveFileId"`
		DriveID     string `json:"driveId"`
		Path        string `json:"path"`
		URI         string `json:"uri"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1024*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": fmt.Sprintf("invalid JSON: %v", err)})
		return
	}

	// Support passing a full hexnote://doc?driveId=...&path=... URI
	if req.URI != "" {
		if u, err := url.Parse(req.URI); err == nil && strings.EqualFold(u.Scheme, "hexnote") {
			q := u.Query()
			if req.DocID == "" {
				req.DocID = q.Get("docId")
			}
			if req.DriveFileID == "" {
				req.DriveFileID = q.Get("driveFileId")
			}
			if req.DriveFileID == "" {
				req.DriveFileID = q.Get("driveId")
			}
			if req.Path == "" {
				req.Path = q.Get("path")
			}
		}
	}
	if req.DriveFileID == "" {
		req.DriveFileID = req.DriveID
	}

	var doc *models.DocumentWithHash
	var err error
	if req.DocID != "" {
		doc, err = s.cfg.Backend.GetDocumentWithHash(req.DocID)
	} else {
		doc, err = s.cfg.Backend.ResolveDocument(req.DriveFileID, req.Path)
	}
	if err != nil || doc == nil {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "document not found"})
		return
	}

	s.cfg.EventBus.Emit("ue:open-doc", map[string]any{
		"docId":       doc.ID,
		"driveFileId": doc.DriveFileID,
		"path":        req.Path,
		"title":       doc.Title,
	})

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":          true,
		"docId":       doc.ID,
		"title":       doc.Title,
		"driveFileId": doc.DriveFileID,
	})
}

func (s *Server) handleUEInsertRef(w http.ResponseWriter, r *http.Request) {
	if !s.requireBearer(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}

	type refItem struct {
		URI      string `json:"uri"`
		Label    string `json:"label"`
		RefType  string `json:"refType,omitempty"`
		Markdown string `json:"markdown,omitempty"`
	}
	var req struct {
		URI      string    `json:"uri"`
		Label    string    `json:"label"`
		RefType  string    `json:"refType"`
		Markdown string    `json:"markdown"`
		Refs     []refItem `json:"refs"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1024*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": fmt.Sprintf("invalid JSON: %v", err)})
		return
	}

	refs := req.Refs
	if len(refs) == 0 && (req.URI != "" || req.Markdown != "") {
		label := req.Label
		if label == "" {
			label = req.URI
		}
		md := req.Markdown
		if md == "" && req.URI != "" {
			md = fmt.Sprintf("[%s](%s)", label, req.URI)
		}
		refs = []refItem{{
			URI:      req.URI,
			Label:    label,
			RefType:  req.RefType,
			Markdown: md,
		}}
	}
	if len(refs) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "uri, markdown, or refs required"})
		return
	}

	// Fill top-level fields from first ref for convenience
	first := refs[0]
	s.cfg.EventBus.Emit("ue:insert-ref", map[string]any{
		"uri":      first.URI,
		"label":    first.Label,
		"refType":  first.RefType,
		"markdown": first.Markdown,
		"refs":     refs,
	})

	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleUECreateDocForRef(w http.ResponseWriter, r *http.Request) {
	if !s.requireBearer(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}
	if s.cfg.Backend == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "backend not initialized"})
		return
	}

	var req struct {
		Title      string `json:"title"`
		ParentID   string `json:"parentId"`
		ParentPath string `json:"parentPath"`
		Content    string `json:"content"`
		IsFolder   bool   `json:"isFolder"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 10*1024*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": fmt.Sprintf("invalid JSON: %v", err)})
		return
	}
	if strings.TrimSpace(req.Title) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "title is required"})
		return
	}

	doc, err := s.cfg.Backend.CreateDocumentWithContent(req.Title, req.ParentID, req.ParentPath, req.Content, req.IsFolder, "ue")
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}

	s.cfg.EventBus.Emit("ue:open-doc", map[string]any{
		"docId":       doc.ID,
		"driveFileId": doc.DriveFileID,
		"title":       doc.Title,
	})

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":  true,
		"doc": doc,
	})
}

func (s *Server) handleUERewriteRef(w http.ResponseWriter, r *http.Request) {
	if !s.requireBearer(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}
	if s.cfg.Backend == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "backend not initialized"})
		return
	}

	var req struct {
		OldPath string `json:"oldPath"`
		NewPath string `json:"newPath"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1024*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": fmt.Sprintf("invalid JSON: %v", err)})
		return
	}
	if req.OldPath == "" || req.NewPath == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "oldPath and newPath are required"})
		return
	}

	updatedIDs, err := s.cfg.Backend.RewriteUEReference(req.OldPath, req.NewPath)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if updatedIDs == nil {
		updatedIDs = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"updatedDocIds": updatedIDs,
	})
}

func (s *Server) handleUEInstances(w http.ResponseWriter, r *http.Request) {
	if !s.requireBearer(w, r) {
		return
	}
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "GET required"})
		return
	}

	live, err := ListLiveUEInstances(s.cfg.AppDataDir)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	// Redact UE bearer tokens from HTTP discovery responses; callers use /api/ue/proxy
	sanitized := make([]models.UEInstance, len(live))
	for i, inst := range live {
		inst.Token = ""
		sanitized[i] = inst
	}
	writeJSON(w, http.StatusOK, map[string]any{"instances": sanitized})
}

func (s *Server) handleUEProxy(w http.ResponseWriter, r *http.Request) {
	if !s.requireBearer(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
		return
	}

	var req struct {
		Method      string          `json:"method"`
		Endpoint    string          `json:"endpoint"`
		Body        json.RawMessage `json:"body"`
		ProjectName string          `json:"projectName"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 25*1024*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": fmt.Sprintf("invalid JSON: %v", err)})
		return
	}

	preferredFolder := ""
	if s.cfg.Backend != nil {
		preferredFolder = s.cfg.Backend.ActiveWorkspaceDriveFolderID()
	}

	inst, err := FindUEInstance(s.cfg.AppDataDir, req.ProjectName, preferredFolder)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"error":   err.Error(),
			"offline": true,
		})
		return
	}

	var bodyBytes []byte
	if len(req.Body) > 0 && string(req.Body) != "null" {
		// If caller passed a JSON-encoded string containing JSON, unwrap it
		if req.Body[0] == '"' {
			var strBody string
			if json.Unmarshal(req.Body, &strBody) == nil {
				bodyBytes = []byte(strBody)
			} else {
				bodyBytes = req.Body
			}
		} else {
			bodyBytes = req.Body
		}
	}

	status, respBytes, contentType, err := CallUE(r.Context(), inst, req.Method, req.Endpoint, bodyBytes)
	if err != nil {
		if strings.Contains(err.Error(), "invalid UE endpoint") || strings.Contains(err.Error(), "unsupported UE proxy method") {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"error":   err.Error(),
			"offline": true,
		})
		return
	}

	if contentType == "" {
		contentType = "application/json"
	}
	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(status)
	_, _ = w.Write(respBytes)
}

func (s *Server) handleUEThumbnail(w http.ResponseWriter, r *http.Request) {
	if !s.hasValidBearer(r) && !s.hasValidQueryToken(r) && !s.hasValidCookieToken(r) {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
		return
	}
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "GET required"})
		return
	}

	assetPath := r.URL.Query().Get("path")
	if assetPath == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "path query param required"})
		return
	}
	projectName := r.URL.Query().Get("projectName")
	preferredFolder := ""
	if s.cfg.Backend != nil {
		preferredFolder = s.cfg.Backend.ActiveWorkspaceDriveFolderID()
	}

	inst, err := FindUEInstance(s.cfg.AppDataDir, projectName, preferredFolder)
	if err != nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{"error": err.Error(), "offline": true})
		return
	}

	endpoint := "/ue/thumbnail?path=" + url.QueryEscape(assetPath)
	status, respBytes, contentType, err := CallUE(r.Context(), inst, http.MethodGet, endpoint, nil)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": err.Error()})
		return
	}
	if contentType == "" {
		contentType = "image/png"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "private, max-age=60")
	w.WriteHeader(status)
	_, _ = w.Write(respBytes)
}

// === Images (Local Cache + Google Drive On-Demand Fallback) ===

func (s *Server) handleImages(w http.ResponseWriter, r *http.Request) {
	if !s.hasValidBearer(r) && !s.hasValidQueryToken(r) && !s.hasValidCookieToken(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	urlPath := strings.Replace(r.URL.Path, "//images/", "/images/", 1)
	parts := strings.SplitN(strings.TrimPrefix(urlPath, "/images/"), "/", 2)
	if len(parts) != 2 {
		http.NotFound(w, r)
		return
	}

	wsID := filepath.Base(parts[0])
	filename := filepath.Base(parts[1])
	if wsID != parts[0] || filename != parts[1] || strings.Contains(parts[0], "..") || strings.Contains(parts[1], "..") {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}

	if s.cfg.AppDataDir == "" {
		http.NotFound(w, r)
		return
	}

	cacheRoot := filepath.Join(s.cfg.AppDataDir, "image_cache")
	absCacheRoot, err := filepath.Abs(cacheRoot)
	if err != nil {
		http.NotFound(w, r)
		return
	}

	imgPath := filepath.Join(absCacheRoot, wsID, filename)
	resolved, err := filepath.Abs(imgPath)
	if err != nil || !strings.HasPrefix(resolved, absCacheRoot+string(filepath.Separator)) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}

	if _, statErr := os.Stat(resolved); statErr == nil {
		http.ServeFile(w, r, resolved)
		return
	}

	// Fallback: download from Drive on-demand and re-cache
	if s.cfg.Backend != nil {
		data, dlErr := s.cfg.Backend.DownloadImageForCache(wsID, filename)
		if dlErr == nil && len(data) > 0 {
			cacheDir := filepath.Join(absCacheRoot, wsID)
			_ = os.MkdirAll(cacheDir, 0700)
			_ = os.WriteFile(resolved, data, 0644)
			http.ServeFile(w, r, resolved)
			return
		}
	}

	http.NotFound(w, r)
}

// === Embedded Frontend Static Files ===

func (s *Server) handleStatic(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Assets == nil {
		http.NotFound(w, r)
		return
	}

	// Normalize double-slash image paths from older editor content
	if strings.HasPrefix(r.URL.Path, "//images/") {
		s.handleImages(w, r)
		return
	}

	// Authenticate initial HTML & static assets via ?token=, Bearer, or HttpOnly cookie
	queryValid := s.hasValidQueryToken(r)
	if !queryValid && !s.hasValidBearer(r) && !s.hasValidCookieToken(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	if queryValid {
		http.SetCookie(w, &http.Cookie{
			Name:     authCookieName,
			Value:    s.token,
			Path:     "/",
			HttpOnly: true,
			SameSite: http.SameSiteStrictMode,
		})
	}

	fileServer := http.FileServer(http.FS(s.cfg.Assets))
	fileServer.ServeHTTP(w, r)
}
