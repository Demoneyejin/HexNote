package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"hexnote/internal/models"

	"github.com/gorilla/websocket"
)

type stubRPCAndBackend struct {
	workspaces      []models.Workspace
	backlinks       []models.BacklinkResult
	docs            map[string]*models.DocumentWithHash
	publishConflict *models.PublishConflictError
	hashConflict    *models.HashConflictError
	rewritten       []string
	driveImageBytes []byte
	activeFolderID  string
}

func (s *stubRPCAndBackend) GetWorkspaces() ([]models.Workspace, error) {
	return s.workspaces, nil
}

func (s *stubRPCAndBackend) PublishDocument(docID string) (*models.Document, error) {
	if s.publishConflict != nil {
		return nil, s.publishConflict
	}
	return &models.Document{ID: docID, Title: "Published"}, nil
}

func (s *stubRPCAndBackend) PatchSection(docID, heading, content, expectedHash string) (*models.DocumentWithHash, error) {
	if s.hashConflict != nil {
		return nil, s.hashConflict
	}
	return &models.DocumentWithHash{Document: models.Document{ID: docID, Content: content}, ContentHash: "newhash"}, nil
}

func (s *stubRPCAndBackend) GetBacklinks(targetPath, targetGUID string) ([]models.BacklinkResult, error) {
	return s.backlinks, nil
}

func (s *stubRPCAndBackend) ResolveDocument(driveFileID, relPath string) (*models.DocumentWithHash, error) {
	for _, d := range s.docs {
		if (driveFileID != "" && d.DriveFileID == driveFileID) || (relPath != "" && strings.EqualFold(d.Title, relPath)) {
			return d, nil
		}
	}
	return nil, fmt.Errorf("not found")
}

func (s *stubRPCAndBackend) GetDocumentWithHash(id string) (*models.DocumentWithHash, error) {
	if d, ok := s.docs[id]; ok {
		return d, nil
	}
	return nil, fmt.Errorf("not found")
}

func (s *stubRPCAndBackend) CreateDocumentWithContent(title, parentID, parentPath, content string, isFolder bool, source string) (*models.DocumentWithHash, error) {
	d := &models.DocumentWithHash{
		Document:    models.Document{ID: "new-doc-1", Title: title, Content: content, Status: "draft"},
		ContentHash: "abc123",
		UELinks:     []string{},
	}
	s.docs[d.ID] = d
	return d, nil
}

func (s *stubRPCAndBackend) RewriteUEReference(oldPath, newPath string) ([]string, error) {
	return s.rewritten, nil
}

func (s *stubRPCAndBackend) DownloadImageForCache(wsID, filename string) ([]byte, error) {
	if len(s.driveImageBytes) > 0 {
		return s.driveImageBytes, nil
	}
	return nil, fmt.Errorf("not found")
}

func (s *stubRPCAndBackend) ActiveWorkspaceDriveFolderID() string {
	return s.activeFolderID
}

func startTestServer(t *testing.T, stub *stubRPCAndBackend) (*Server, string) {
	t.Helper()
	dir := t.TempDir()
	bus := NewEventBus()
	assets := fstest.MapFS{
		"index.html": {Data: []byte("<html><body>HexNote</body></html>")},
		"js/app.js":  {Data: []byte("console.log('ok');")},
	}
	srv, err := New(Config{
		AppDataDir:     dir,
		Port:           0,
		Assets:         assets,
		RPCReceiver:    stub,
		Backend:        stub,
		EventBus:       bus,
		WriteDiscovery: true,
	})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	if err := srv.Start(); err != nil {
		t.Fatalf("server.Start: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})
	return srv, dir
}

func TestServerDiscoverySecurityAndRPC(t *testing.T) {
	stub := &stubRPCAndBackend{
		workspaces: []models.Workspace{{ID: "ws-1", Name: "Studio"}},
		docs: map[string]*models.DocumentWithHash{
			"doc-1": {Document: models.Document{ID: "doc-1", Title: "Hero", DriveFileID: "drv-1"}, ContentHash: "h1", UELinks: []string{}},
		},
		backlinks: []models.BacklinkResult{{DocumentID: "doc-1", Title: "Hero", RefType: "asset", RawURI: "ue://asset/Game/BP_Hero"}},
		rewritten: []string{"doc-1"},
	}

	srv, dir := startTestServer(t, stub)
	info := srv.Info()
	baseURL := fmt.Sprintf("http://127.0.0.1:%d", info.Port)

	if len(info.Token) != 64 {
		t.Fatalf("expected 64-hex token, got len %d", len(info.Token))
	}

	// Discovery file must exist and CheckExistingServer must detect live instance
	liveInfo, alive := CheckExistingServer(dir)
	if !alive || liveInfo == nil || liveInfo.Port != info.Port || liveInfo.Token != info.Token {
		t.Fatalf("CheckExistingServer failed: info=%+v alive=%v", liveInfo, alive)
	}

	// 1. /api/health unauthenticated 200
	resp, err := http.Get(baseURL + "/api/health")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/health: status=%v err=%v", resp, err)
	}
	resp.Body.Close()

	// 2. Non-loopback Origin rejected with 403 even on /api/health and RPC
	req, _ := http.NewRequest(http.MethodPost, baseURL+"/api/rpc/GetWorkspaces", strings.NewReader(`{"args":[]}`))
	req.Header.Set("Origin", "https://evil.com")
	req.Header.Set("Authorization", "Bearer "+info.Token)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("evil origin request: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("expected 403 for evil Origin, got %d", resp.StatusCode)
	}

	// 3. Missing / wrong Bearer token returns 401
	req, _ = http.NewRequest(http.MethodPost, baseURL+"/api/rpc/GetWorkspaces", strings.NewReader(`{"args":[]}`))
	resp, _ = http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("expected 401 without Bearer token, got %d", resp.StatusCode)
	}

	req, _ = http.NewRequest(http.MethodPost, baseURL+"/api/rpc/GetWorkspaces", strings.NewReader(`{"args":[]}`))
	req.Header.Set("Authorization", "Bearer wrongtoken")
	resp, _ = http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("expected 401 with wrong Bearer token, got %d", resp.StatusCode)
	}

	// 4. Valid RPC call with loopback Origin succeeds
	req, _ = http.NewRequest(http.MethodPost, baseURL+"/api/rpc/GetWorkspaces", strings.NewReader(`{"args":[]}`))
	req.Header.Set("Authorization", "Bearer "+info.Token)
	req.Header.Set("Origin", "http://wails.localhost")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("RPC GetWorkspaces: %v", err)
	}
	var rpcOut struct {
		Result []models.Workspace `json:"result"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&rpcOut)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || len(rpcOut.Result) != 1 || rpcOut.Result[0].Name != "Studio" {
		t.Fatalf("unexpected RPC response: status=%d result=%+v", resp.StatusCode, rpcOut)
	}

	// 5. Unknown RPC method returns 404
	req, _ = http.NewRequest(http.MethodPost, baseURL+"/api/rpc/NotAllowedMethod", strings.NewReader(`{"args":[]}`))
	req.Header.Set("Authorization", "Bearer "+info.Token)
	resp, _ = http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("expected 404 for unknown method, got %d", resp.StatusCode)
	}

	// 6. Conflict errors return HTTP 409 with structured conflict payload
	stub.publishConflict = &models.PublishConflictError{
		DocumentID:        "doc-1",
		RemoteModifiedAt:  time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC),
		LastModifyingUser: "Teammate",
		RemoteContent:     "Teammate content",
	}
	req, _ = http.NewRequest(http.MethodPost, baseURL+"/api/rpc/PublishDocument", strings.NewReader(`{"args":["doc-1"]}`))
	req.Header.Set("Authorization", "Bearer "+info.Token)
	resp, _ = http.DefaultClient.Do(req)
	var conflictOut struct {
		Error    string                       `json:"error"`
		Conflict *models.PublishConflictError `json:"conflict"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&conflictOut)
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict || conflictOut.Conflict == nil || conflictOut.Conflict.LastModifyingUser != "Teammate" {
		t.Fatalf("expected 409 with PublishConflictError, got status=%d body=%+v", resp.StatusCode, conflictOut)
	}

	stub.hashConflict = &models.HashConflictError{
		DocumentID:   "doc-1",
		ExpectedHash: "old",
		CurrentHash:  "cur",
	}
	req, _ = http.NewRequest(http.MethodPost, baseURL+"/api/rpc/PatchSection", strings.NewReader(`{"args":["doc-1","Overview","Body","old"]}`))
	req.Header.Set("Authorization", "Bearer "+info.Token)
	resp, _ = http.DefaultClient.Do(req)
	var hashOut struct {
		Conflict *models.HashConflictError `json:"conflict"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&hashOut)
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict || hashOut.Conflict == nil || hashOut.Conflict.CurrentHash != "cur" {
		t.Fatalf("expected 409 with HashConflictError, got status=%d body=%+v", resp.StatusCode, hashOut)
	}

	// 7. Cookie auth from GET /?token=... enables /images/{wsID}/{filename} + Drive fallback
	resp, err = http.Get(baseURL + "/?token=" + info.Token)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /?token=...: status=%v err=%v", resp, err)
	}
	cookies := resp.Cookies()
	resp.Body.Close()
	if len(cookies) == 0 || cookies[0].Name != authCookieName {
		t.Fatalf("expected auth cookie set on /?token=..., got %+v", cookies)
	}

	stub.driveImageBytes = []byte("fake-png-bytes")
	imgReq, _ := http.NewRequest(http.MethodGet, baseURL+"/images/ws-1/img-test.png", nil)
	imgReq.AddCookie(cookies[0])
	imgResp, err := http.DefaultClient.Do(imgReq)
	if err != nil || imgResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /images with cookie: status=%v err=%v", imgResp, err)
	}
	imgBytes, _ := io.ReadAll(imgResp.Body)
	imgResp.Body.Close()
	if string(imgBytes) != "fake-png-bytes" {
		t.Errorf("expected re-cached Drive image bytes, got %q", string(imgBytes))
	}
	// Verify it was cached on disk
	if _, err := os.Stat(filepath.Join(dir, "image_cache", "ws-1", "img-test.png")); err != nil {
		t.Errorf("expected downloaded image cached on disk: %v", err)
	}
}

func TestServerWebSocketAndUEEndpointsAndProxy(t *testing.T) {
	stub := &stubRPCAndBackend{
		docs: map[string]*models.DocumentWithHash{
			"doc-1": {Document: models.Document{ID: "doc-1", Title: "Hero", DriveFileID: "drv-1"}, ContentHash: "h1", UELinks: []string{}},
		},
		backlinks:      []models.BacklinkResult{{DocumentID: "doc-1", Title: "Hero", RefType: "asset", RawURI: "ue://asset/Game/BP_Hero"}},
		rewritten:      []string{"doc-1"},
		activeFolderID: "drive-folder-match",
	}

	srv, dir := startTestServer(t, stub)
	info := srv.Info()
	baseURL := fmt.Sprintf("http://127.0.0.1:%d", info.Port)

	// 1. WebSocket without token fails with 401
	wsURLBad := fmt.Sprintf("ws://127.0.0.1:%d/api/ws", info.Port)
	if _, resp, err := websocket.DefaultDialer.Dial(wsURLBad, nil); err == nil || (resp != nil && resp.StatusCode != http.StatusUnauthorized) {
		t.Fatalf("expected 401 for unauthenticated WS, got err=%v resp=%v", err, resp)
	}

	// 2. WebSocket with valid token receives EventBus broadcasts
	wsURL := fmt.Sprintf("ws://127.0.0.1:%d/api/ws?token=%s", info.Port, info.Token)
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("WS dial failed: %v", err)
	}
	defer conn.Close()

	// Trigger POST /api/ue/open-doc -> should broadcast ue:open-doc over WebSocket
	req, _ := http.NewRequest(http.MethodPost, baseURL+"/api/ue/open-doc", strings.NewReader(`{"driveFileId":"drv-1"}`))
	req.Header.Set("Authorization", "Bearer "+info.Token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("POST /api/ue/open-doc: resp=%v err=%v", resp, err)
	}
	resp.Body.Close()

	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	var wsMsg struct {
		Event string         `json:"event"`
		Data  map[string]any `json:"data"`
	}
	if err := conn.ReadJSON(&wsMsg); err != nil {
		t.Fatalf("WS ReadJSON: %v", err)
	}
	if wsMsg.Event != "ue:open-doc" || wsMsg.Data["docId"] != "doc-1" {
		t.Fatalf("unexpected WS event: %+v", wsMsg)
	}

	// Trigger POST /api/ue/insert-ref -> broadcasts ue:insert-ref
	req, _ = http.NewRequest(http.MethodPost, baseURL+"/api/ue/insert-ref", strings.NewReader(`{"uri":"ue://asset/Game/BP_Hero","label":"BP_Hero"}`))
	req.Header.Set("Authorization", "Bearer "+info.Token)
	resp, _ = http.DefaultClient.Do(req)
	resp.Body.Close()

	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	if err := conn.ReadJSON(&wsMsg); err != nil {
		t.Fatalf("WS ReadJSON insert-ref: %v", err)
	}
	if wsMsg.Event != "ue:insert-ref" || wsMsg.Data["uri"] != "ue://asset/Game/BP_Hero" {
		t.Fatalf("unexpected insert-ref WS event: %+v", wsMsg)
	}

	// 3. Backlinks & Rewrite endpoints
	req, _ = http.NewRequest(http.MethodGet, baseURL+"/api/ue/backlinks?target=/Game/BP_Hero", nil)
	req.Header.Set("Authorization", "Bearer "+info.Token)
	resp, _ = http.DefaultClient.Do(req)
	var blOut struct {
		Backlinks []models.BacklinkResult `json:"backlinks"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&blOut)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || len(blOut.Backlinks) != 1 {
		t.Fatalf("unexpected backlinks response: status=%d out=%+v", resp.StatusCode, blOut)
	}

	req, _ = http.NewRequest(http.MethodPost, baseURL+"/api/ue/rewrite-ref", strings.NewReader(`{"oldPath":"/Game/Old","newPath":"/Game/New"}`))
	req.Header.Set("Authorization", "Bearer "+info.Token)
	resp, _ = http.DefaultClient.Do(req)
	var rwOut struct {
		OK            bool     `json:"ok"`
		UpdatedDocIDs []string `json:"updatedDocIds"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&rwOut)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !rwOut.OK || len(rwOut.UpdatedDocIDs) != 1 {
		t.Fatalf("unexpected rewrite-ref response: status=%d out=%+v", resp.StatusCode, rwOut)
	}

	// 4. UE Proxy when offline returns 503 {offline: true}
	req, _ = http.NewRequest(http.MethodPost, baseURL+"/api/ue/proxy", strings.NewReader(`{"method":"GET","endpoint":"/ue/status"}`))
	req.Header.Set("Authorization", "Bearer "+info.Token)
	resp, _ = http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("expected 503 when UE offline, got %d", resp.StatusCode)
	}

	// 5. Register a live mock UE HTTP server + a stale dead-PID UE instance
	const ueToken = "ue-secret-token-64hex"
	mockUE := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+ueToken {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/ue/status":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"connected":true,"projectName":"ProjectStealyDann"}`))
		case "/ue/thumbnail":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("PNGDATA"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockUE.Close()

	var uePort int
	_, _ = fmt.Sscanf(mockUE.URL, "http://127.0.0.1:%d", &uePort)
	ueDir := UEInstancesDir(dir)
	_ = os.MkdirAll(ueDir, 0700)
	liveInstBytes, _ := json.Marshal(models.UEInstance{
		ProjectName:            "ProjectStealyDann",
		UProjectPath:           "g:/ProjectStealyDann/ProjectStealyDann.uproject",
		Port:                   uePort,
		Token:                  ueToken,
		PID:                    os.Getpid(),
		EngineVersion:          "5.9",
		WorkspaceDriveFolderID: "drive-folder-match",
	})
	deadInstBytes, _ := json.Marshal(models.UEInstance{
		ProjectName: "DeadProject",
		Port:        59999,
		Token:       "dead",
		PID:         99999999,
	})
	_ = os.WriteFile(filepath.Join(ueDir, "live.json"), liveInstBytes, 0600)
	_ = os.WriteFile(filepath.Join(ueDir, "dead.json"), deadInstBytes, 0600)

	// GET /api/ue/instances must return only live instance AND redact Token
	req, _ = http.NewRequest(http.MethodGet, baseURL+"/api/ue/instances", nil)
	req.Header.Set("Authorization", "Bearer "+info.Token)
	resp, _ = http.DefaultClient.Do(req)
	var instOut struct {
		Instances []models.UEInstance `json:"instances"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&instOut)
	resp.Body.Close()
	if len(instOut.Instances) != 1 || instOut.Instances[0].ProjectName != "ProjectStealyDann" || instOut.Instances[0].Token != "" {
		t.Fatalf("unexpected /api/ue/instances response: %+v", instOut)
	}

	// POST /api/ue/proxy forwards with UE token and streams raw JSON
	req, _ = http.NewRequest(http.MethodPost, baseURL+"/api/ue/proxy", bytes.NewReader([]byte(`{"method":"GET","endpoint":"/ue/status"}`)))
	req.Header.Set("Authorization", "Bearer "+info.Token)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST /api/ue/proxy: %v", err)
	}
	proxyBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(proxyBody), "ProjectStealyDann") {
		t.Fatalf("unexpected proxy output: status=%d body=%s", resp.StatusCode, string(proxyBody))
	}

	// SSRF guard: endpoint not starting with /ue/ must fail with 400
	req, _ = http.NewRequest(http.MethodPost, baseURL+"/api/ue/proxy", strings.NewReader(`{"method":"GET","endpoint":"/etc/passwd"}`))
	req.Header.Set("Authorization", "Bearer "+info.Token)
	resp, _ = http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("expected 400 for non-/ue/ endpoint, got %d", resp.StatusCode)
	}

	// GET /api/ue/thumbnail?path=...&token=... proxies PNG bytes
	thumbResp, err := http.Get(baseURL + "/api/ue/thumbnail?path=/Game/BP_Hero&token=" + info.Token)
	if err != nil || thumbResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/ue/thumbnail: resp=%v err=%v", thumbResp, err)
	}
	thumbBytes, _ := io.ReadAll(thumbResp.Body)
	thumbResp.Body.Close()
	if string(thumbBytes) != "PNGDATA" {
		t.Errorf("unexpected thumbnail body: %q", string(thumbBytes))
	}
}

func TestStaleServerInfoCleanup(t *testing.T) {
	dir := t.TempDir()
	stale := models.ServerInfo{
		Port:    59876,
		Token:   "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		PID:     99999999,
		Version: "1",
	}
	if err := WriteServerInfo(dir, stale); err != nil {
		t.Fatalf("WriteServerInfo: %v", err)
	}
	if _, alive := CheckExistingServer(dir); alive {
		t.Fatal("expected dead PID server.json to be treated as stale")
	}
	if _, err := os.Stat(ServerInfoPath(dir)); !os.IsNotExist(err) {
		t.Errorf("expected stale server.json to be cleaned up, stat err=%v", err)
	}
}
