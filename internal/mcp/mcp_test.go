package mcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type mockDaemon struct {
	server    *httptest.Server
	port      int
	token     string
	mu        sync.Mutex
	ueOnline  bool
	instances []UEInstance
	docs      map[string]*DocumentPayload
	rpcCalls  []string
	proxyReqs []ueProxyRequest
	// Optional hooks for testing conflicts & custom responses
	publishConflict *map[string]any
	forcePublished  bool
	uploadedImages  map[string]string // filename -> base64
}

func newMockDaemon(t *testing.T, token string) *mockDaemon {
	t.Helper()
	m := &mockDaemon{
		token:    token,
		ueOnline: true,
		instances: []UEInstance{
			{
				ProjectName:            "ProjectStealyDann",
				UProjectPath:           `g:\ProjectStealyDann\ProjectStealyDann.uproject`,
				Port:                   49152,
				PID:                    9999,
				EngineVersion:          "5.9",
				WorkspaceDriveFolderID: "drive-folder-123",
			},
		},
		docs: map[string]*DocumentPayload{
			"doc-1": {
				ID:          "doc-1",
				Title:       "Combat System",
				Content:     "# Combat\n\nSee [BP_Hero](ue://asset/Game/Characters/BP_Hero).\n\n## Damage\n\nBase damage = 10.",
				ParentID:    "folder-1",
				WorkspaceID: "ws-1",
				DriveFileID: "drive-doc-1",
				Status:      "published",
			},
		},
		uploadedImages: make(map[string]string),
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "pid": 4242})
	})

	requireAuth := func(w http.ResponseWriter, r *http.Request) bool {
		m.mu.Lock()
		expected := "Bearer " + m.token
		m.mu.Unlock()
		if r.Header.Get("Authorization") != expected {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "unauthorized"})
			return false
		}
		return true
	}

	mux.HandleFunc("/api/rpc/", func(w http.ResponseWriter, r *http.Request) {
		if !requireAuth(w, r) {
			return
		}
		method := strings.TrimPrefix(r.URL.Path, "/api/rpc/")
		var req struct {
			Args []json.RawMessage `json:"args"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": err.Error()})
			return
		}

		m.mu.Lock()
		m.rpcCalls = append(m.rpcCalls, method)
		m.mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		m.handleRPC(w, method, req.Args)
	})

	mux.HandleFunc("/api/ue/instances", func(w http.ResponseWriter, r *http.Request) {
		if !requireAuth(w, r) {
			return
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if !m.ueOnline {
			_ = json.NewEncoder(w).Encode(map[string]any{"instances": []UEInstance{}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"instances": m.instances})
	})

	mux.HandleFunc("/api/ue/backlinks", func(w http.ResponseWriter, r *http.Request) {
		if !requireAuth(w, r) {
			return
		}
		target := r.URL.Query().Get("target")
		guid := r.URL.Query().Get("guid")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"backlinks": []map[string]any{
				{
					"documentId":  "doc-1",
					"title":       "Combat System",
					"driveFileId": "drive-doc-1",
					"refType":     "asset",
					"rawUri":      "ue://asset" + target,
					"guid":        guid,
				},
			},
		})
	})

	mux.HandleFunc("/api/ue/proxy", func(w http.ResponseWriter, r *http.Request) {
		if !requireAuth(w, r) {
			return
		}
		var req ueProxyRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": err.Error()})
			return
		}

		m.mu.Lock()
		m.proxyReqs = append(m.proxyReqs, req)
		online := m.ueOnline
		m.mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		if !online {
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "no UE instance connected", "offline": true})
			return
		}

		m.handleUEProxy(w, req)
	})

	m.server = httptest.NewServer(mux)
	u, err := url.Parse(m.server.URL)
	if err != nil {
		t.Fatalf("parse mock server url: %v", err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatalf("parse mock server port: %v", err)
	}
	m.port = port
	t.Cleanup(m.server.Close)
	return m
}

func (m *mockDaemon) writeServerJSON(t *testing.T, dir string) {
	t.Helper()
	m.mu.Lock()
	data, err := json.Marshal(ServerInfo{
		Port:    m.port,
		Token:   m.token,
		PID:     4242,
		Version: "1",
	})
	m.mu.Unlock()
	if err != nil {
		t.Fatalf("marshal server.json: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "server.json"), data, 0600); err != nil {
		t.Fatalf("write server.json: %v", err)
	}
}

func (m *mockDaemon) handleRPC(w http.ResponseWriter, method string, args []json.RawMessage) {
	strArg := func(i int) string {
		if i >= len(args) {
			return ""
		}
		var s string
		_ = json.Unmarshal(args[i], &s)
		return s
	}
	boolArg := func(i int) bool {
		if i >= len(args) {
			return false
		}
		var b bool
		_ = json.Unmarshal(args[i], &b)
		return b
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	switch method {
	case "GetWorkspaces":
		_ = json.NewEncoder(w).Encode(map[string]any{
			"result": []WorkspacePayload{
				{ID: "ws-1", Name: "StealyDann Wiki", DriveFolderID: "drive-folder-123", IsActive: true},
				{ID: "ws-2", Name: "Archive", DriveFolderID: "drive-folder-999", IsActive: false},
			},
		})
	case "GetActiveWorkspace":
		_ = json.NewEncoder(w).Encode(map[string]any{
			"result": WorkspacePayload{ID: "ws-1", Name: "StealyDann Wiki", DriveFolderID: "drive-folder-123", IsActive: true},
		})
	case "GetWorkspaceByDriveFolderID":
		fid := strArg(0)
		if fid == "drive-folder-999" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": WorkspacePayload{ID: "ws-2", Name: "Archive", DriveFolderID: "drive-folder-999", IsActive: false},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"result": nil})
	case "SwitchWorkspace":
		wsID := strArg(0)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"result": WorkspacePayload{ID: wsID, Name: "Switched-" + wsID, IsActive: true},
		})
	case "TriggerSync":
		_ = json.NewEncoder(w).Encode(map[string]any{
			"result": map[string]any{
				"updatedIds":  []string{"doc-1"},
				"deletedIds":  []string{"doc-old"},
				"detachedIds": []string{},
			},
		})
	case "GetDocumentTree":
		_ = json.NewEncoder(w).Encode(map[string]any{
			"result": []map[string]any{
				{"document": m.docs["doc-1"], "children": []any{}},
			},
		})
	case "SearchDocuments":
		q := strArg(0)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"result": []map[string]any{
				{"id": "doc-1", "title": "Combat System", "snippet": "Matched: " + q},
			},
		})
	case "GetDocumentWithHash":
		id := strArg(0)
		doc, ok := m.docs[id]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "document not found"})
			return
		}
		copyDoc := *doc
		copyDoc.ContentHash = ContentHash(copyDoc.Content)
		copyDoc.UELinks = ExtractUELinks(copyDoc.Content)
		_ = json.NewEncoder(w).Encode(map[string]any{"result": copyDoc})
	case "ResolveDocument":
		driveID := strArg(0)
		relPath := strArg(1)
		for _, doc := range m.docs {
			if (driveID != "" && doc.DriveFileID == driveID) || (relPath != "" && strings.Contains(relPath, "Combat")) {
				copyDoc := *doc
				copyDoc.ContentHash = ContentHash(copyDoc.Content)
				_ = json.NewEncoder(w).Encode(map[string]any{"result": copyDoc})
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": "document not found"})
	case "CreateDocumentWithContent":
		title := strArg(0)
		parentID := strArg(1)
		content := strArg(3)
		isFolder := boolArg(4)
		doc := &DocumentPayload{
			ID:          fmt.Sprintf("doc-%d", len(m.docs)+1),
			Title:       title,
			Content:     content,
			ParentID:    parentID,
			WorkspaceID: "ws-1",
			IsFolder:    isFolder,
			Status:      "draft",
			ContentHash: ContentHash(content),
			UELinks:     ExtractUELinks(content),
		}
		m.docs[doc.ID] = doc
		_ = json.NewEncoder(w).Encode(map[string]any{"result": doc})
	case "UpdateDocumentExternal":
		id := strArg(0)
		title := strArg(1)
		content := strArg(2)
		expectedHash := strArg(3)
		doc, ok := m.docs[id]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "document not found"})
			return
		}
		curHash := ContentHash(doc.Content)
		if expectedHash != "" && expectedHash != curHash {
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error": "hash mismatch",
				"conflict": map[string]any{
					"documentId":   id,
					"expectedHash": expectedHash,
					"currentHash":  curHash,
				},
			})
			return
		}
		doc.Title = title
		doc.Content = content
		doc.Status = "draft"
		doc.ContentHash = ContentHash(content)
		_ = json.NewEncoder(w).Encode(map[string]any{"result": doc})
	case "PatchSection":
		id := strArg(0)
		heading := strArg(1)
		sectionContent := strArg(2)
		expectedHash := strArg(3)
		doc, ok := m.docs[id]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "document not found"})
			return
		}
		curHash := ContentHash(doc.Content)
		if expectedHash != "" && expectedHash != curHash {
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error": "content hash mismatch",
				"conflict": map[string]any{
					"documentId":   id,
					"expectedHash": expectedHash,
					"currentHash":  curHash,
				},
			})
			return
		}
		doc.Content = doc.Content + "\n\n## " + heading + "\n\n" + sectionContent
		doc.Status = "draft"
		doc.ContentHash = ContentHash(doc.Content)
		_ = json.NewEncoder(w).Encode(map[string]any{"result": doc})
	case "AppendToDocument":
		id := strArg(0)
		appendContent := strArg(1)
		expectedHash := strArg(2)
		doc, ok := m.docs[id]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "document not found"})
			return
		}
		curHash := ContentHash(doc.Content)
		if expectedHash != "" && expectedHash != curHash {
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error": "content hash mismatch",
				"conflict": map[string]any{
					"documentId":   id,
					"expectedHash": expectedHash,
					"currentHash":  curHash,
				},
			})
			return
		}
		doc.Content = doc.Content + "\n" + appendContent
		doc.Status = "draft"
		doc.ContentHash = ContentHash(doc.Content)
		_ = json.NewEncoder(w).Encode(map[string]any{"result": doc})
	case "PublishDocument":
		id := strArg(0)
		if m.publishConflict != nil {
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error":    "remote document modified after local sync",
				"conflict": *m.publishConflict,
			})
			return
		}
		doc := m.docs[id]
		doc.Status = "published"
		_ = json.NewEncoder(w).Encode(map[string]any{"result": doc})
	case "ForcePublishDocument":
		id := strArg(0)
		m.forcePublished = true
		doc := m.docs[id]
		doc.Status = "published"
		_ = json.NewEncoder(w).Encode(map[string]any{"result": doc})
	case "UploadImage":
		b64 := strArg(0)
		filename := strArg(1)
		m.uploadedImages[filename] = b64
		_ = json.NewEncoder(w).Encode(map[string]any{
			"result": "/images/ws-1/img-" + filename,
		})
	default:
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": "unknown rpc method: " + method})
	}
}

func (m *mockDaemon) handleUEProxy(w http.ResponseWriter, req ueProxyRequest) {
	switch {
	case req.Endpoint == "/ue/status":
		_ = json.NewEncoder(w).Encode(map[string]any{
			"connected":              true,
			"projectName":            "ProjectStealyDann",
			"engineVersion":          "5.9",
			"activeMap":              "/Game/Maps/L_Museum",
			"workspaceDriveFolderId": "drive-folder-123",
			"selectedAssets":         []string{"/Game/Characters/BP_Hero"},
			"selectedActors":         []any{},
		})
	case strings.HasPrefix(req.Endpoint, "/ue/search/assets"):
		_ = json.NewEncoder(w).Encode(map[string]any{
			"assets": []map[string]any{
				{"name": "BP_Hero", "path": "/Game/Characters/BP_Hero", "class": "Blueprint", "uri": "ue://asset/Game/Characters/BP_Hero"},
			},
		})
	case strings.HasPrefix(req.Endpoint, "/ue/search/actors"):
		_ = json.NewEncoder(w).Encode(map[string]any{
			"actors": []map[string]any{
				{"label": "Guard_01", "guid": "AAAA1111BBBB2222", "class": "BP_Guard_C", "mapPath": "/Game/Maps/L_Museum", "loaded": true, "uri": "ue://actor/Game/Maps/L_Museum?guid=AAAA1111BBBB2222&label=Guard_01"},
			},
		})
	case strings.HasPrefix(req.Endpoint, "/ue/inspect/blueprint"):
		_ = json.NewEncoder(w).Encode(map[string]any{
			"path":        "/Game/Characters/BP_Hero",
			"class":       "Blueprint",
			"parentClass": "Character",
			"variables":   []map[string]any{{"name": "MaxStamina", "type": "float"}},
			"functions":   []map[string]any{{"name": "TrySteal", "graph": "TrySteal"}},
			"graphs": []map[string]any{
				{
					"name": "EventGraph",
					"nodes": []map[string]any{
						{"guid": "1122334455667788", "title": "Event BeginPlay", "uri": "ue://bp-node/Game/Characters/BP_Hero?graph=EventGraph&node=1122334455667788"},
					},
				},
			},
		})
	case strings.HasPrefix(req.Endpoint, "/ue/search/cpp"):
		_ = json.NewEncoder(w).Encode(map[string]any{
			"results": []map[string]any{
				{"file": "Source/ProjectStealyDann/StealthComponent.cpp", "symbol": "UStealthComponent::ComputeNoise", "line": 42, "uri": "ue://cpp/Source/ProjectStealyDann/StealthComponent.cpp?symbol=UStealthComponent::ComputeNoise&line=42"},
			},
		})
	case req.Endpoint == "/ue/validate-links":
		var results []LinkValidationItem
		bodyMap, _ := req.Body.(map[string]any)
		rawURIs, _ := bodyMap["uris"].([]any)
		for _, item := range rawURIs {
			uri, _ := item.(string)
			switch {
			case strings.Contains(uri, "Missing"):
				results = append(results, LinkValidationItem{
					URI:        uri,
					Valid:      false,
					Reason:     "Asset not found in AssetRegistry",
					Suggestion: "ue://asset/Game/Characters/BP_Hero",
				})
			case strings.Contains(uri, "OldHero"):
				results = append(results, LinkValidationItem{
					URI:         uri,
					Valid:       false,
					RedirectURI: "ue://asset/Game/Characters/BP_Hero",
					Reason:      "Asset redirected",
				})
			default:
				results = append(results, LinkValidationItem{
					URI:   uri,
					Valid: true,
				})
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"results": results})
	case req.Endpoint == "/ue/capture-viewport":
		fakePNG := base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\nfake-png-bytes"))
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":          true,
			"imageBase64": fakePNG,
			"cameraUri":   "ue://camera/Game/Maps/L_Museum?loc=120.5,-340.0,210.0&rot=-15.0,90.0,0.0",
			"mapPath":     "/Game/Maps/L_Museum",
			"width":       1280,
			"height":      720,
			"filename":    "viewport_20261202_180000.png",
		})
	default:
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": "unknown UE endpoint: " + req.Endpoint})
	}
}

func runStdioSession(t *testing.T, srv *Server, requests ...string) []jsonRPCResponse {
	t.Helper()
	input := strings.Join(requests, "\n") + "\n"
	var out bytes.Buffer
	if err := srv.Serve(context.Background(), strings.NewReader(input), &out); err != nil {
		t.Fatalf("Serve returned error: %v", err)
	}
	var responses []jsonRPCResponse
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var resp jsonRPCResponse
		if err := json.Unmarshal([]byte(line), &resp); err != nil {
			t.Fatalf("invalid JSON-RPC response line %q: %v", line, err)
		}
		responses = append(responses, resp)
	}
	return responses
}

func decodeToolResultJSON(t *testing.T, resp jsonRPCResponse) (ToolCallResult, map[string]any) {
	t.Helper()
	if resp.Error != nil {
		t.Fatalf("unexpected JSON-RPC error: code=%d msg=%s", resp.Error.Code, resp.Error.Message)
	}
	b, err := json.Marshal(resp.Result)
	if err != nil {
		t.Fatalf("marshal result: %v", err)
	}
	var tr ToolCallResult
	if err := json.Unmarshal(b, &tr); err != nil {
		t.Fatalf("unmarshal ToolCallResult: %v", err)
	}
	if len(tr.Content) == 0 {
		t.Fatalf("expected non-empty ToolCallResult.Content")
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(tr.Content[0].Text), &payload); err != nil {
		t.Fatalf("unmarshal tool content JSON %q: %v", tr.Content[0].Text, err)
	}
	return tr, payload
}

func TestStdioFramingInitializePingAndToolsList(t *testing.T) {
	dir := t.TempDir()
	mock := newMockDaemon(t, "test-token-123")
	mock.writeServerJSON(t, dir)

	srv := NewServer(NewDaemonClient(dir))
	resps := runStdioSession(t, srv,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05"}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":"init-2","method":"initialize","params":{"protocolVersion":"2025-03-26"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"ping"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":4,"method":"unknown/method"}`,
		`{not-valid-json`,
	)

	// Notification must NOT emit a response, so 6 responses for 7 messages.
	if len(resps) != 6 {
		t.Fatalf("expected 6 responses (notification produces none), got %d", len(resps))
	}

	init1, _ := resps[0].Result.(map[string]any)
	if init1["protocolVersion"] != "2024-11-05" {
		t.Fatalf("expected protocolVersion 2024-11-05, got %v", init1["protocolVersion"])
	}
	init2, _ := resps[1].Result.(map[string]any)
	if init2["protocolVersion"] != "2025-03-26" {
		t.Fatalf("expected protocolVersion 2025-03-26, got %v", init2["protocolVersion"])
	}
	if resps[2].Error != nil {
		t.Fatalf("ping failed: %+v", resps[2].Error)
	}

	// Verify all 19 expected tools exist with valid schemas.
	listBytes, _ := json.Marshal(resps[3].Result)
	var listRes struct {
		Tools []ToolDefinition `json:"tools"`
	}
	if err := json.Unmarshal(listBytes, &listRes); err != nil {
		t.Fatalf("unmarshal tools/list: %v", err)
	}
	expectedTools := []string{
		"hexnote_list_workspaces",
		"hexnote_switch_workspace",
		"hexnote_sync_pull",
		"hexnote_get_tree",
		"hexnote_search",
		"hexnote_read_doc",
		"hexnote_get_backlinks",
		"hexnote_create_doc",
		"hexnote_update_doc",
		"hexnote_patch_section",
		"hexnote_append_doc",
		"hexnote_publish_doc",
		"ue_status",
		"ue_search_assets",
		"ue_search_actors",
		"ue_inspect_blueprint",
		"ue_find_cpp_symbol",
		"ue_validate_links",
		"ue_capture_viewport",
	}
	found := make(map[string]ToolDefinition, len(listRes.Tools))
	for _, tool := range listRes.Tools {
		found[tool.Name] = tool
		if tool.Description == "" {
			t.Errorf("tool %s missing description", tool.Name)
		}
		if tool.InputSchema["type"] != "object" {
			t.Errorf("tool %s inputSchema.type = %v, want object", tool.Name, tool.InputSchema["type"])
		}
	}
	for _, name := range expectedTools {
		if _, ok := found[name]; !ok {
			t.Errorf("expected tool %q in tools/list", name)
		}
	}

	if resps[4].Error == nil || resps[4].Error.Code != errCodeMethodNotFound {
		t.Fatalf("expected method-not-found error (-32601), got %+v", resps[4].Error)
	}
	if resps[5].Error == nil || resps[5].Error.Code != errCodeParseError {
		t.Fatalf("expected parse error (-32700), got %+v", resps[5].Error)
	}
}

func TestDaemonClientAutoSpawnAndTokenRotation(t *testing.T) {
	dir := t.TempDir()
	mock := newMockDaemon(t, "initial-token")

	client := NewDaemonClient(dir)
	client.startupTimeout = 2 * time.Second
	client.pollInterval = 20 * time.Millisecond

	spawned := 0
	client.spawnFn = func() error {
		spawned++
		// Simulate async daemon boot writing server.json shortly after spawn.
		go func() {
			time.Sleep(50 * time.Millisecond)
			mock.writeServerJSON(t, dir)
		}()
		return nil
	}

	raw, err := client.RPC(context.Background(), "GetWorkspaces")
	if err != nil {
		t.Fatalf("RPC after auto-spawn failed: %v", err)
	}
	if spawned != 1 {
		t.Fatalf("expected spawnFn to be called once, got %d", spawned)
	}
	if !strings.Contains(string(raw), "StealyDann Wiki") {
		t.Fatalf("unexpected GetWorkspaces result: %s", string(raw))
	}

	// Simulate daemon restarting and rotating its token on disk.
	mock.mu.Lock()
	mock.token = "rotated-token-456"
	mock.mu.Unlock()
	mock.writeServerJSON(t, dir)

	raw2, err := client.RPC(context.Background(), "GetActiveWorkspace")
	if err != nil {
		t.Fatalf("RPC after token rotation failed: %v", err)
	}
	if !strings.Contains(string(raw2), "ws-1") {
		t.Fatalf("unexpected GetActiveWorkspace result: %s", string(raw2))
	}
	if spawned != 1 {
		t.Fatalf("token rotation should re-read healthy server.json without respawning, spawned=%d", spawned)
	}
}

func TestCreateDocDraftAndLinkValidationWarnings(t *testing.T) {
	dir := t.TempDir()
	mock := newMockDaemon(t, "tok-create")
	mock.writeServerJSON(t, dir)

	srv := NewServer(NewDaemonClient(dir))
	content := "# Stealth\n\nValid [Hero](ue://asset/Game/Characters/BP_Hero), camera [Vista](ue://camera/Game/Maps/L_Museum?loc=1,2,3&rot=0,90,0), broken [Missing](ue://asset/Game/MissingBP), redirect [Old](ue://asset/Game/OldHero)."
	callReq, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "hexnote_create_doc",
			"arguments": map[string]any{
				"title":      "Stealth Overview",
				"parentPath": "Gameplay",
				"content":    content,
			},
		},
	})

	resps := runStdioSession(t, srv, string(callReq))
	tr, payload := decodeToolResultJSON(t, resps[0])
	if tr.IsError {
		t.Fatalf("hexnote_create_doc should succeed with validation warnings, got isError=true: %v", payload)
	}
	if payload["status"] != "draft" {
		t.Fatalf("expected newly created doc to stay in draft status, got %v", payload["status"])
	}
	if payload["contentHash"] != ContentHash(content) {
		t.Fatalf("unexpected contentHash: got %v want %s", payload["contentHash"], ContentHash(content))
	}
	if payload["ueOnline"] != true {
		t.Fatalf("expected ueOnline=true, got %v", payload["ueOnline"])
	}

	validation, _ := payload["linkValidation"].([]any)
	if len(validation) != 4 {
		t.Fatalf("expected 4 link validation entries, got %d: %v", len(validation), validation)
	}
	warnings, _ := payload["warnings"].([]any)
	if len(warnings) != 2 {
		t.Fatalf("expected 2 warnings (broken + redirect), got %d: %v", len(warnings), warnings)
	}

	// Verify graceful offline degradation when UE is disconnected.
	mock.mu.Lock()
	mock.ueOnline = false
	mock.mu.Unlock()

	respsOffline := runStdioSession(t, srv, string(callReq))
	trOff, payloadOff := decodeToolResultJSON(t, respsOffline[0])
	if trOff.IsError {
		t.Fatalf("hexnote_create_doc should succeed even when UE is offline, got %v", payloadOff)
	}
	if payloadOff["status"] != "draft" || payloadOff["ueOnline"] != false {
		t.Fatalf("expected draft + ueOnline=false when UE offline, got %v", payloadOff)
	}
}

func TestPatchSectionHashConflictAndSuccess(t *testing.T) {
	dir := t.TempDir()
	mock := newMockDaemon(t, "tok-patch")
	mock.writeServerJSON(t, dir)

	srv := NewServer(NewDaemonClient(dir))

	// 1. Wrong expectedHash triggers conflict surfacing.
	badReq, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "hexnote_patch_section",
			"arguments": map[string]any{
				"docId":        "doc-1",
				"heading":      "Damage",
				"content":      "Updated damage formula.",
				"expectedHash": "deadbeef-stale-hash",
			},
		},
	})
	resps := runStdioSession(t, srv, string(badReq))
	tr, payload := decodeToolResultJSON(t, resps[0])
	if !tr.IsError {
		t.Fatalf("expected isError=true on hash conflict, got %v", payload)
	}
	if payload["conflict"] != true || payload["conflictType"] != "hash_conflict" {
		t.Fatalf("expected structured hash_conflict payload, got %v", payload)
	}
	if payload["currentHash"] != ContentHash(mock.docs["doc-1"].Content) {
		t.Fatalf("expected currentHash in conflict payload, got %v", payload["currentHash"])
	}

	// 2. Correct expectedHash succeeds, keeps draft status, and validates UE links.
	goodHash := ContentHash(mock.docs["doc-1"].Content)
	goodReq, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "hexnote_patch_section",
			"arguments": map[string]any{
				"docId":        "doc-1",
				"heading":      "Damage",
				"content":      "Uses [BP_Hero](ue://asset/Game/Characters/BP_Hero).",
				"expectedHash": goodHash,
			},
		},
	})
	resps2 := runStdioSession(t, srv, string(goodReq))
	tr2, payload2 := decodeToolResultJSON(t, resps2[0])
	if tr2.IsError {
		t.Fatalf("expected valid patch to succeed, got %v", payload2)
	}
	if payload2["status"] != "draft" {
		t.Fatalf("expected patched doc to stay draft, got %v", payload2["status"])
	}
}

func TestPublishDocDriveConflictSurfacingAndForce(t *testing.T) {
	dir := t.TempDir()
	mock := newMockDaemon(t, "tok-pub")
	conflict := map[string]any{
		"documentId":        "doc-1",
		"remoteModifiedAt":  "2026-12-02T17:30:00Z",
		"lastModifyingUser": "teammate@example.com",
		"remoteContent":     "# Combat\n\nTeammate's newer changes.",
	}
	mock.publishConflict = &conflict
	mock.writeServerJSON(t, dir)

	srv := NewServer(NewDaemonClient(dir))

	// Default publish (force=false) MUST surface conflict without overwriting.
	reqDefault := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"hexnote_publish_doc","arguments":{"docId":"doc-1"}}}`
	resps := runStdioSession(t, srv, reqDefault)
	tr, payload := decodeToolResultJSON(t, resps[0])
	if !tr.IsError {
		t.Fatalf("expected isError=true on Drive publish conflict")
	}
	if payload["conflict"] != true || payload["conflictType"] != "publish_conflict" {
		t.Fatalf("expected publish_conflict payload, got %v", payload)
	}
	if payload["lastModifyingUser"] != "teammate@example.com" {
		t.Fatalf("expected lastModifyingUser in conflict payload, got %v", payload)
	}
	if payload["remoteContent"] != "# Combat\n\nTeammate's newer changes." {
		t.Fatalf("expected remoteContent in conflict payload, got %v", payload)
	}
	if mock.forcePublished {
		t.Fatalf("ForcePublishDocument must NOT be called when force=false")
	}

	// Explicit force=true invokes ForcePublishDocument.
	reqForce := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"hexnote_publish_doc","arguments":{"docId":"doc-1","force":true}}}`
	resps2 := runStdioSession(t, srv, reqForce)
	tr2, payload2 := decodeToolResultJSON(t, resps2[0])
	if tr2.IsError {
		t.Fatalf("expected force publish to succeed, got %v", payload2)
	}
	if !mock.forcePublished || payload2["published"] != true || payload2["status"] != "published" {
		t.Fatalf("expected ForcePublishDocument success, got %v", payload2)
	}
}

func TestUECaptureViewportImageAndCameraMarkdown(t *testing.T) {
	dir := t.TempDir()
	mock := newMockDaemon(t, "tok-cap")
	mock.writeServerJSON(t, dir)

	srv := NewServer(NewDaemonClient(dir))
	req := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"ue_capture_viewport","arguments":{"caption":"Museum Entry Hall"}}}`
	resps := runStdioSession(t, srv, req)
	tr, payload := decodeToolResultJSON(t, resps[0])
	if tr.IsError {
		t.Fatalf("ue_capture_viewport failed: %v", payload)
	}
	md, _ := payload["markdown"].(string)
	if !strings.Contains(md, "![Museum Entry Hall](/images/ws-1/img-viewport_20261202_180000.png)") {
		t.Fatalf("markdown missing embedded image: %q", md)
	}
	if !strings.Contains(md, "ue://camera/Game/Maps/L_Museum?loc=120.5,-340.0,210.0&rot=-15.0,90.0,0.0") {
		t.Fatalf("markdown missing clickable camera URI: %q", md)
	}
	if _, uploaded := mock.uploadedImages["viewport_20261202_180000.png"]; !uploaded {
		t.Fatalf("expected PNG to be uploaded via UploadImage RPC")
	}
}

func TestAllDiscoveryWorkspaceAndUEGroundingTools(t *testing.T) {
	dir := t.TempDir()
	mock := newMockDaemon(t, "tok-all")
	mock.writeServerJSON(t, dir)

	srv := NewServer(NewDaemonClient(dir))
	resps := runStdioSession(t, srv,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"hexnote_list_workspaces","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"hexnote_switch_workspace","arguments":{"driveFolderId":"drive-folder-999"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"hexnote_sync_pull","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"hexnote_get_tree","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"hexnote_search","arguments":{"query":"Combat"}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"hexnote_read_doc","arguments":{"path":"Combat System"}}}`,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"hexnote_get_backlinks","arguments":{"targetPath":"/Game/Characters/BP_Hero"}}}`,
		`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"hexnote_update_doc","arguments":{"docId":"doc-1","content":"Updated [Hero](ue://asset/Game/Characters/BP_Hero)"}}}`,
		`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"hexnote_append_doc","arguments":{"docId":"doc-1","content":"\nAppended note."}}}`,
		`{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"ue_status","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":11,"method":"tools/call","params":{"name":"ue_search_assets","arguments":{"query":"Hero","class":"Blueprint","limit":10}}}`,
		`{"jsonrpc":"2.0","id":12,"method":"tools/call","params":{"name":"ue_search_actors","arguments":{"query":"Guard","level":"/Game/Maps/L_Museum"}}}`,
		`{"jsonrpc":"2.0","id":13,"method":"tools/call","params":{"name":"ue_inspect_blueprint","arguments":{"path":"/Game/Characters/BP_Hero"}}}`,
		`{"jsonrpc":"2.0","id":14,"method":"tools/call","params":{"name":"ue_find_cpp_symbol","arguments":{"symbol":"ComputeNoise"}}}`,
		`{"jsonrpc":"2.0","id":15,"method":"tools/call","params":{"name":"ue_validate_links","arguments":{"uris":["ue://asset/Game/Characters/BP_Hero","ue://asset/Game/Missing"]}}}`,
	)

	if len(resps) != 15 {
		t.Fatalf("expected 15 responses, got %d", len(resps))
	}
	for i, resp := range resps {
		tr, payload := decodeToolResultJSON(t, resp)
		if tr.IsError {
			t.Fatalf("call #%d unexpectedly errored: %v", i+1, payload)
		}
	}

	// Verify switch_workspace resolved driveFolderId -> ws-2.
	_, switchPayload := decodeToolResultJSON(t, resps[1])
	wsObj, _ := switchPayload["workspace"].(map[string]any)
	if wsObj["id"] != "ws-2" {
		t.Fatalf("expected driveFolderId lookup to switch to ws-2, got %v", wsObj)
	}

	// Verify read_doc returned contentHash and ueLinks.
	_, readPayload := decodeToolResultJSON(t, resps[5])
	if readPayload["contentHash"] == "" {
		t.Fatalf("expected non-empty contentHash from hexnote_read_doc")
	}
	links, _ := readPayload["ueLinks"].([]any)
	if len(links) != 1 || links[0] != "ue://asset/Game/Characters/BP_Hero" {
		t.Fatalf("unexpected ueLinks from hexnote_read_doc: %v", links)
	}

	// Verify update_doc preserved existing title "Combat System" when title was omitted.
	_, updatePayload := decodeToolResultJSON(t, resps[7])
	updatedDoc, _ := updatePayload["doc"].(map[string]any)
	if updatedDoc["title"] != "Combat System" {
		t.Fatalf("expected hexnote_update_doc to preserve existing title, got %v", updatedDoc["title"])
	}

	// Verify ue_validate_links reported allValid=false when one URI is missing.
	_, valPayload := decodeToolResultJSON(t, resps[14])
	if valPayload["allValid"] != false {
		t.Fatalf("expected allValid=false, got %v", valPayload)
	}
}

func TestExtractUELinksEdgeCases(t *testing.T) {
	md := strings.Join([]string{
		"[Hero](ue://asset/Game/Characters/BP_Hero?action=open)",
		"[Cam](ue://camera/Game/Maps/Main?loc=10.5,-20,30&rot=-5,180,0)",
		"Duplicate ue://asset/Game/Characters/BP_Hero?action=open.",
		"Code `ue://cpp/Source/Game/MyActor.cpp?symbol=AMyActor::Tick&line=88`.",
		"Node [BeginPlay](ue://bp-node/Game/BP_Hero?graph=EventGraph&node=ABCD1234).",
	}, "\n")

	got := ExtractUELinks(md)
	want := []string{
		"ue://asset/Game/Characters/BP_Hero?action=open",
		"ue://camera/Game/Maps/Main?loc=10.5,-20,30&rot=-5,180,0",
		"ue://cpp/Source/Game/MyActor.cpp?symbol=AMyActor::Tick&line=88",
		"ue://bp-node/Game/BP_Hero?graph=EventGraph&node=ABCD1234",
	}
	if len(got) != len(want) {
		t.Fatalf("ExtractUELinks got %d links (%v), want %d (%v)", len(got), got, len(want), want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("link[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestLargePayloadContextCancelAndOfflineUEStatus(t *testing.T) {
	dir := t.TempDir()
	mock := newMockDaemon(t, "tok-edge")
	mock.ueOnline = false
	mock.writeServerJSON(t, dir)

	srv := NewServer(NewDaemonClient(dir))

	// 1. Large (>128KB) document payload exceeds bufio.Scanner's default 64KB limit.
	largeContent := strings.Repeat("Stealth design note line.\n", 6000) // ~156KB
	largeReq, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      101,
		"method":  "tools/call",
		"params": map[string]any{
			"name": "hexnote_create_doc",
			"arguments": map[string]any{
				"title":   "Large Spec",
				"content": largeContent,
			},
		},
	})

	// 2. Folder creation should not attempt UE link validation.
	folderReq := `{"jsonrpc":"2.0","id":102,"method":"tools/call","params":{"name":"hexnote_create_doc","arguments":{"title":"Gameplay","isFolder":true}}}`

	// 3. ue_status when UE is offline returns connected=false cleanly (not isError).
	statusReq := `{"jsonrpc":"2.0","id":103,"method":"tools/call","params":{"name":"ue_status","arguments":{}}}`

	resps := runStdioSession(t, srv, string(largeReq), folderReq, statusReq)
	if len(resps) != 3 {
		t.Fatalf("expected 3 responses, got %d", len(resps))
	}

	trLarge, largePayload := decodeToolResultJSON(t, resps[0])
	if trLarge.IsError || largePayload["contentHash"] != ContentHash(largeContent) {
		t.Fatalf("large payload create failed: isError=%v payload=%v", trLarge.IsError, largePayload)
	}

	trFolder, folderPayload := decodeToolResultJSON(t, resps[1])
	if trFolder.IsError || folderPayload["status"] != "draft" {
		t.Fatalf("folder create failed: isError=%v payload=%v", trFolder.IsError, folderPayload)
	}

	trStatus, statusPayload := decodeToolResultJSON(t, resps[2])
	if trStatus.IsError || statusPayload["connected"] != false {
		t.Fatalf("offline ue_status should return connected=false without error, got isError=%v payload=%v", trStatus.IsError, statusPayload)
	}

	// 4. Context cancellation exits Serve cleanly even on an open blocking pipe.
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	defer pr.Close()
	defer pw.Close()

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		var out bytes.Buffer
		done <- srv.Serve(ctx, pr, &out)
	}()

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("expected nil error on ctx cancel, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("Serve did not exit promptly after context cancellation")
	}
}

func TestCheckHealthFailClosed(t *testing.T) {
	cases := []struct {
		name string
		body string
		want bool
	}{
		{name: "empty body rejected", body: "", want: false},
		{name: "non-json html rejected", body: "<html>ok</html>", want: false},
		{name: "missing ok field rejected", body: `{"status":"running"}`, want: false},
		{name: "ok false rejected", body: `{"ok":false,"pid":123}`, want: false},
		{name: "ok true accepted", body: `{"ok":true,"pid":123}`, want: true},
	}

	client := NewDaemonClient(t.TempDir())
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			u, err := url.Parse(srv.URL)
			if err != nil {
				t.Fatalf("parse url: %v", err)
			}
			port, err := strconv.Atoi(u.Port())
			if err != nil {
				t.Fatalf("parse port: %v", err)
			}

			got := client.checkHealth(context.Background(), port)
			if got != tc.want {
				t.Fatalf("checkHealth(%q) = %v, want %v", tc.body, got, tc.want)
			}
		})
	}
}

func TestExplicitProjectNameOverridesBackendLinkValidation(t *testing.T) {
	dir := t.TempDir()
	token := "tok-multiproj"

	var proxyCalls []ueProxyRequest
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/health" {
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "pid": 100})
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/rpc/CreateDocumentWithContent":
			var req struct {
				Args []json.RawMessage `json:"args"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			var title, content string
			_ = json.Unmarshal(req.Args[0], &title)
			_ = json.Unmarshal(req.Args[3], &content)
			// Backend pre-validates against default UE project where asset is marked valid.
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": DocumentPayload{
					ID:          "doc-multi",
					Title:       title,
					Content:     content,
					Status:      "draft",
					ContentHash: ContentHash(content),
					UELinks:     ExtractUELinks(content),
					LinkValidation: []LinkValidationItem{
						{URI: "ue://asset/Game/Characters/BP_Hero", Valid: true},
					},
				},
			})
		case "/api/ue/proxy":
			var req ueProxyRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			proxyCalls = append(proxyCalls, req)
			// SecondProject reports the asset missing so we can distinguish it from backend default.
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []LinkValidationItem{
					{
						URI:    "ue://asset/Game/Characters/BP_Hero",
						Valid:  false,
						Reason: "Missing in " + req.ProjectName,
					},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()

	u, _ := url.Parse(ts.URL)
	port, _ := strconv.Atoi(u.Port())
	data, _ := json.Marshal(ServerInfo{Port: port, Token: token, PID: 100, Version: "1"})
	if err := os.WriteFile(filepath.Join(dir, "server.json"), data, 0600); err != nil {
		t.Fatalf("write server.json: %v", err)
	}

	srv := NewServer(NewDaemonClient(dir))

	// 1. No projectName -> reuses backend pre-validation without calling /api/ue/proxy.
	reqDefault := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"hexnote_create_doc","arguments":{"title":"Default Proj","content":"See [Hero](ue://asset/Game/Characters/BP_Hero)"}}}`
	// 2. Explicit projectName -> bypasses backend default-instance pre-validation and calls /api/ue/proxy with projectName.
	reqExplicit := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"hexnote_create_doc","arguments":{"title":"Second Proj","content":"See [Hero](ue://asset/Game/Characters/BP_Hero)","projectName":"SecondProject"}}}`

	resps := runStdioSession(t, srv, reqDefault, reqExplicit)
	if len(resps) != 2 {
		t.Fatalf("expected 2 responses, got %d", len(resps))
	}

	_, p1 := decodeToolResultJSON(t, resps[0])
	if len(proxyCalls) != 1 {
		t.Fatalf("expected exactly 1 /api/ue/proxy call (for explicit projectName only), got %d", len(proxyCalls))
	}
	if proxyCalls[0].ProjectName != "SecondProject" {
		t.Fatalf("expected proxy call projectName=SecondProject, got %q", proxyCalls[0].ProjectName)
	}
	if _, hasWarnings := p1["warnings"]; hasWarnings {
		t.Fatalf("expected default project pre-validation to have no warnings, got %v", p1["warnings"])
	}

	_, p2 := decodeToolResultJSON(t, resps[1])
	warnings, _ := p2["warnings"].([]any)
	if len(warnings) != 1 || !strings.Contains(fmt.Sprint(warnings[0]), "Missing in SecondProject") {
		t.Fatalf("expected warning from SecondProject validation, got %v", p2)
	}
}
