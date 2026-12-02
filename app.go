package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"hexnote/internal/drive"
	"hexnote/internal/export"
	"hexnote/internal/models"
	"hexnote/internal/server"
	"hexnote/internal/storage"

	"github.com/pkg/browser"
	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"
	googledrive "google.golang.org/api/drive/v3"
)

// driveClientAPI is the Drive API surface used by App (*drive.Client implements it).
type driveClientAPI interface {
	drive.DriveSyncClient
	GetUserEmail() (string, error)
	ListFolders(parentID string) ([]models.DriveFolder, error)
	CreateFolder(name, parentID string) (*models.DriveFolder, error)
	SearchSharedFolders(query string) ([]models.DriveFolder, error)
	GetFolderByID(folderID string) (*models.DriveFolder, error)
	CreateFile(name, folderID, content string) (string, error)
	UpdateFile(fileID, name, content string) error
	UploadBinaryFile(name, folderID string, data []byte) (string, error)
	EnsureFolder(parentID, name string) (string, error)
	TrashFile(fileID string) error
	GetFileMetadata(fileID string) (*models.FileMetadata, error)
	AddPermission(folderID, email, role string) (*googledrive.Permission, error)
	ListPermissions(folderID string) ([]*googledrive.Permission, error)
	RemovePermission(folderID, permissionID string) error
	ListRevisions(fileID string) ([]models.Revision, error)
	DownloadRevision(fileID, revisionID string) (string, error)
}

type App struct {
	ctx         context.Context
	isWails     bool
	db          *storage.Database
	appDataDir  string
	authMgr     *drive.AuthManager
	driveClient driveClientAPI
	syncMgr     *drive.SyncManager
	eventBus    *server.EventBus
	localServer *server.Server
	listenPort  int
	assetsFS    fs.FS
}

func NewApp() *App {
	return &App{
		eventBus: server.NewEventBus(),
	}
}

func (a *App) effectiveAppDataDir() (string, error) {
	if a.appDataDir != "" {
		return a.appDataDir, nil
	}
	return appDataDir()
}

func (a *App) initCore(ctx context.Context, dataDir string, isWails bool) error {
	a.ctx = ctx
	a.isWails = isWails
	if a.eventBus == nil {
		a.eventBus = server.NewEventBus()
	}

	if dataDir == "" {
		var err error
		dataDir, err = appDataDir()
		if err != nil {
			return fmt.Errorf("get app data dir: %w", err)
		}
	}

	db, err := storage.NewDatabase(dataDir)
	if err != nil {
		return fmt.Errorf("init database: %w", err)
	}
	a.db = db
	a.appDataDir = dataDir

	if isWails && ctx != nil {
		a.eventBus.SetWailsEmitter(func(event string, data any) {
			wailsRuntime.EventsEmit(ctx, event, data)
		})
	} else {
		a.eventBus.SetWailsEmitter(nil)
	}

	// Initialize auth manager
	a.authMgr = drive.NewAuthManager(dataDir)
	a.authMgr.SetEventEmitter(a.eventBus.Emit)
	if isWails && ctx != nil {
		a.authMgr.SetWailsContext(ctx)
	}
	a.authMgr.LoadCredentials() // no-op if credentials.json missing

	// If we have a valid token, connect to Drive
	if a.authMgr.HasValidToken() {
		a.initDriveClient()
	}
	return nil
}

func (a *App) startLocalServer(writeDiscovery bool) error {
	srv, err := server.New(server.Config{
		AppDataDir:     a.appDataDir,
		Port:           a.listenPort,
		Assets:         a.assetsFS,
		RPCReceiver:    a,
		Backend:        a,
		EventBus:       a.eventBus,
		WriteDiscovery: writeDiscovery,
	})
	if err != nil {
		return err
	}
	if err := srv.Start(); err != nil {
		return err
	}
	a.localServer = srv
	return nil
}

func (a *App) startup(ctx context.Context) {
	if err := a.initCore(ctx, a.appDataDir, true); err != nil {
		fmt.Fprintf(os.Stderr, "Failed to initialize HexNote: %v\n", err)
		return
	}
	if err := a.startLocalServer(true); err != nil {
		fmt.Fprintf(os.Stderr, "Failed to start local HTTP+WS server: %v\n", err)
	}
}

func (a *App) startupHeadless(ctx context.Context, dataDir string) error {
	if err := a.initCore(ctx, dataDir, false); err != nil {
		return err
	}
	if err := a.startLocalServer(true); err != nil {
		a.shutdown(context.Background())
		return err
	}
	return nil
}

func (a *App) initDriveClient() {
	ts := a.authMgr.GetTokenSource(context.Background())
	if ts == nil {
		return
	}
	client, err := drive.NewClient(context.Background(), ts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to create drive client: %v\n", err)
		return
	}
	a.driveClient = client
	a.syncMgr = drive.NewSyncManager(client, a.db, a.appDataDir)
}

func (a *App) shutdown(ctx context.Context) {
	if a.localServer != nil {
		shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_ = a.localServer.Shutdown(shutCtx)
		cancel()
		a.localServer = nil
	}
	if a.db != nil {
		_ = a.db.Close()
		a.db = nil
	}
}

// === Local Server & UE Bridge helpers ===

// GetServerInfo returns the running local HTTP+WS server info (port, token, pid, version).
func (a *App) GetServerInfo() (*models.ServerInfo, error) {
	if a.localServer != nil {
		info := a.localServer.Info()
		return &info, nil
	}
	dataDir, err := a.effectiveAppDataDir()
	if err != nil {
		return nil, err
	}
	return server.ReadServerInfo(dataDir)
}

// GetUEInstances returns all live Unreal Engine instances (with bearer tokens stripped).
func (a *App) GetUEInstances() ([]models.UEInstance, error) {
	dataDir, err := a.effectiveAppDataDir()
	if err != nil {
		return nil, err
	}
	live, err := server.ListLiveUEInstances(dataDir)
	if err != nil {
		return nil, err
	}
	out := make([]models.UEInstance, len(live))
	for i, inst := range live {
		inst.Token = ""
		out[i] = inst
	}
	return out, nil
}

// UEProxy forwards a GET/POST request to a live Unreal Engine instance and returns the raw JSON string.
func (a *App) UEProxy(method string, endpoint string, bodyJSON string, projectName string) (string, error) {
	dataDir, err := a.effectiveAppDataDir()
	if err != nil {
		return "", err
	}
	inst, err := server.FindUEInstance(dataDir, projectName, a.ActiveWorkspaceDriveFolderID())
	if err != nil {
		return "", err
	}
	var bodyBytes []byte
	if strings.TrimSpace(bodyJSON) != "" {
		bodyBytes = []byte(bodyJSON)
	}
	status, respBytes, _, err := server.CallUE(context.Background(), inst, method, endpoint, bodyBytes)
	if err != nil {
		return "", err
	}
	if status < 200 || status >= 300 {
		// If UE returned a JSON payload (e.g. {"ok":false,"error":"..."}), preserve it cleanly
		if len(respBytes) > 0 && json.Valid(respBytes) {
			return string(respBytes), nil
		}
		return "", fmt.Errorf("UE HTTP %d: %s", status, strings.TrimSpace(string(respBytes)))
	}
	return string(respBytes), nil
}

// OpenExternalURL safely opens an http:// or https:// URL in the system browser.
func (a *App) OpenExternalURL(rawURL string) error {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return fmt.Errorf("invalid URL: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("unsupported URL scheme %q: only http and https are allowed", u.Scheme)
	}
	if a.isWails && a.ctx != nil {
		wailsRuntime.BrowserOpenURL(a.ctx, rawURL)
		return nil
	}
	return browser.OpenURL(rawURL)
}

// ActiveWorkspaceDriveFolderID implements server.Backend.
func (a *App) ActiveWorkspaceDriveFolderID() string {
	if a.db == nil {
		return ""
	}
	ws, err := a.db.GetActiveWorkspace()
	if err != nil || ws == nil {
		return ""
	}
	return ws.DriveFolderID
}

// DownloadImageForCache implements server.Backend for on-demand Drive image fallback.
func (a *App) DownloadImageForCache(wsID, filename string) ([]byte, error) {
	if a.db == nil || a.driveClient == nil {
		return nil, fmt.Errorf("not signed in")
	}
	imgAsset, err := a.db.GetImageAsset(wsID, filename)
	if err != nil || imgAsset == nil || imgAsset.DriveFileID == "" {
		return nil, fmt.Errorf("image not found")
	}
	return a.driveClient.DownloadBinaryData(imgAsset.DriveFileID)
}

// === Auth methods ===

func (a *App) GetAuthStatus() (*models.AuthStatus, error) {
	status := &models.AuthStatus{
		HasCredentials: a.authMgr != nil && a.authMgr.HasCredentials(),
		IsSignedIn:     a.authMgr != nil && a.authMgr.HasValidToken() && a.driveClient != nil,
	}
	if status.IsSignedIn {
		email, err := a.driveClient.GetUserEmail()
		if err == nil {
			status.UserEmail = email
		}
	}
	return status, nil
}

func (a *App) ImportCredentials(jsonContent string) error {
	return a.authMgr.SaveCredentials(jsonContent)
}

func (a *App) StartOAuthFlow() error {
	// The auth flow completes asynchronously — frontend listens for auth:complete event
	// After which it should call OnAuthComplete
	return a.authMgr.StartOAuthFlow()
}

// OnAuthComplete is called by the frontend after receiving auth:complete event
func (a *App) OnAuthComplete() (*models.AuthStatus, error) {
	a.initDriveClient()
	return a.GetAuthStatus()
}

func (a *App) SignOut() error {
	a.driveClient = nil
	a.syncMgr = nil
	return a.authMgr.SignOut()
}

// === Workspace methods ===

func (a *App) GetWorkspaces() ([]models.Workspace, error) {
	return a.db.GetWorkspaces()
}

func (a *App) GetActiveWorkspace() (*models.Workspace, error) {
	return a.db.GetActiveWorkspace()
}

func (a *App) GetWorkspaceByDriveFolderID(folderID string) (*models.Workspace, error) {
	return a.db.GetWorkspaceByDriveFolderID(folderID)
}

func (a *App) CreateWorkspace(name string, driveFolderID string) (*models.Workspace, error) {
	ws, err := a.db.CreateWorkspace(name, driveFolderID)
	if err != nil {
		return nil, err
	}
	// Auto-switch to the new workspace
	return a.db.SwitchWorkspace(ws.ID)
}

func (a *App) SwitchWorkspace(workspaceID string) (*models.Workspace, error) {
	return a.db.SwitchWorkspace(workspaceID)
}

func (a *App) DeleteWorkspace(workspaceID string) error {
	return a.db.DeleteWorkspace(workspaceID)
}

func (a *App) RenameWorkspace(workspaceID string, newName string) error {
	return a.db.RenameWorkspace(workspaceID, newName)
}

// === Drive folder browsing ===

func (a *App) ListDriveFolders(parentFolderID string) ([]models.DriveFolder, error) {
	if a.driveClient == nil {
		return nil, fmt.Errorf("not signed in")
	}
	return a.driveClient.ListFolders(parentFolderID)
}

func (a *App) CreateDriveFolder(name string, parentFolderID string) (*models.DriveFolder, error) {
	if a.driveClient == nil {
		return nil, fmt.Errorf("not signed in")
	}
	return a.driveClient.CreateFolder(name, parentFolderID)
}

func (a *App) SearchSharedFolders(query string) ([]models.DriveFolder, error) {
	if a.driveClient == nil {
		return nil, fmt.Errorf("not signed in")
	}
	return a.driveClient.SearchSharedFolders(query)
}

// ResolveFolderLink extracts a folder ID from a Google Drive URL and returns its metadata.
func (a *App) ResolveFolderLink(link string) (*models.DriveFolder, error) {
	if a.driveClient == nil {
		return nil, fmt.Errorf("not signed in")
	}
	folderID := parseDriveFolderID(link)
	if folderID == "" {
		return nil, fmt.Errorf("could not extract folder ID from the link")
	}
	return a.driveClient.GetFolderByID(folderID)
}

// === Document methods (workspace-aware) ===

func (a *App) CreateDocument(title string, parentID string, isFolder bool) (*models.Document, error) {
	ws, _ := a.db.GetActiveWorkspace()
	if ws == nil {
		return nil, fmt.Errorf("no active workspace — create or select a workspace first")
	}
	return a.db.CreateDocument(title, parentID, ws.ID, isFolder)
}

// CreateDocumentWithContent creates a new draft document (optionally resolving/creating
// intermediate folders from parentPath), writes content, validates any ue:// links
// when UE is online, and broadcasts tree:changed.
func (a *App) CreateDocumentWithContent(title string, parentID string, parentPath string, content string, isFolder bool, source string) (*models.DocumentWithHash, error) {
	ws, _ := a.db.GetActiveWorkspace()
	if ws == nil {
		return nil, fmt.Errorf("no active workspace — create or select a workspace first")
	}

	resolvedParentID, err := a.ensureParentFolderPath(ws.ID, parentID, parentPath)
	if err != nil {
		return nil, err
	}

	doc, err := a.db.CreateDocument(title, resolvedParentID, ws.ID, isFolder)
	if err != nil {
		return nil, err
	}

	if !isFolder && content != "" {
		doc, err = a.db.UpdateDocument(doc.ID, title, content)
		if err != nil {
			return nil, err
		}
	}

	wrapped := a.wrapDocumentWithHash(doc, !isFolder)
	a.eventBus.Emit("tree:changed", map[string]any{"workspaceId": ws.ID})
	return wrapped, nil
}

func (a *App) ensureParentFolderPath(workspaceID, parentID, parentPath string) (string, error) {
	if parentID != "" {
		if _, err := a.getValidatedDoc(parentID); err != nil {
			return "", fmt.Errorf("invalid parentId: %w", err)
		}
		return parentID, nil
	}

	parentPath = strings.TrimSpace(strings.ReplaceAll(parentPath, "\\", "/"))
	parentPath = strings.Trim(parentPath, "/")
	if parentPath == "" {
		return "", nil
	}

	tree, err := a.db.GetDocumentTree(workspaceID)
	if err != nil {
		return "", err
	}

	segments := strings.Split(parentPath, "/")
	curNodes := tree
	curParentID := ""
	for _, seg := range segments {
		seg = strings.TrimSpace(seg)
		if seg == "" {
			continue
		}
		var found *models.TreeNode
		for _, n := range curNodes {
			if n.Document.IsFolder && strings.EqualFold(n.Document.Title, seg) {
				found = n
				break
			}
		}
		if found != nil {
			curParentID = found.Document.ID
			curNodes = found.Children
		} else {
			created, err := a.db.CreateDocument(seg, curParentID, workspaceID, true)
			if err != nil {
				return "", err
			}
			curParentID = created.ID
			curNodes = nil
		}
	}
	return curParentID, nil
}

func (a *App) wrapDocumentWithHash(doc *models.Document, validateUE bool) *models.DocumentWithHash {
	ueLinks := storage.ExtractUEURIs(doc.Content)
	wrapped := &models.DocumentWithHash{
		Document:    *doc,
		ContentHash: storage.ContentHash(doc.Content),
		UELinks:     ueLinks,
	}
	if validateUE && len(ueLinks) > 0 && a.appDataDir != "" {
		wrapped.LinkValidation = server.ValidateUELinks(
			context.Background(),
			a.appDataDir,
			a.ActiveWorkspaceDriveFolderID(),
			ueLinks,
		)
	}
	return wrapped
}

func (a *App) GetDocument(id string) (*models.Document, error) {
	return a.getValidatedDoc(id)
}

func (a *App) GetDocumentWithHash(id string) (*models.DocumentWithHash, error) {
	doc, err := a.getValidatedDoc(id)
	if err != nil {
		return nil, err
	}
	return a.wrapDocumentWithHash(doc, false), nil
}

func (a *App) ResolveDocument(driveFileID string, relPath string) (*models.DocumentWithHash, error) {
	ws, _ := a.db.GetActiveWorkspace()
	if ws == nil {
		return nil, fmt.Errorf("no active workspace")
	}
	doc, err := a.db.ResolveDocument(ws.ID, driveFileID, relPath)
	if err != nil {
		return nil, err
	}
	return a.wrapDocumentWithHash(doc, false), nil
}

func (a *App) UpdateDocument(id string, title string, content string) (*models.Document, error) {
	if _, err := a.getValidatedDoc(id); err != nil {
		return nil, err
	}
	return a.db.UpdateDocument(id, title, content)
}

// UpdateDocumentExternal updates a document from an external actor (AI/MCP/UE/other window)
// with SHA-256 optimistic locking, validates ue:// links when UE is online, and broadcasts
// doc:external-update + tree:changed so open editors stay in sync without auto-save clobbering.
func (a *App) UpdateDocumentExternal(id string, title string, content string, expectedHash string, source string) (*models.DocumentWithHash, error) {
	existing, err := a.getValidatedDoc(id)
	if err != nil {
		return nil, err
	}
	if expectedHash != "" {
		curHash := storage.ContentHash(existing.Content)
		if curHash != expectedHash {
			return nil, &models.HashConflictError{
				DocumentID:   id,
				ExpectedHash: expectedHash,
				CurrentHash:  curHash,
			}
		}
	}
	if strings.TrimSpace(title) == "" {
		title = existing.Title
	}
	if strings.TrimSpace(source) == "" {
		source = "external"
	}

	updated, err := a.db.UpdateDocument(id, title, content)
	if err != nil {
		return nil, err
	}
	wrapped := a.wrapDocumentWithHash(updated, true)

	a.eventBus.Emit("doc:external-update", map[string]any{
		"docId":       updated.ID,
		"title":       updated.Title,
		"content":     updated.Content,
		"contentHash": wrapped.ContentHash,
		"source":      source,
	})
	a.eventBus.Emit("tree:changed", map[string]any{"workspaceId": updated.WorkspaceID})

	return wrapped, nil
}

// PatchSection updates or inserts a Markdown section with SHA-256 optimistic locking,
// validates ue:// links when UE is online, and emits doc:external-update + tree:changed.
func (a *App) PatchSection(docID string, heading string, newContent string, expectedHash string) (*models.DocumentWithHash, error) {
	if _, err := a.getValidatedDoc(docID); err != nil {
		return nil, err
	}
	updated, err := a.db.PatchSection(docID, heading, newContent, expectedHash)
	if err != nil {
		return nil, err
	}
	wrapped := a.wrapDocumentWithHash(updated, true)

	a.eventBus.Emit("doc:external-update", map[string]any{
		"docId":       updated.ID,
		"title":       updated.Title,
		"content":     updated.Content,
		"contentHash": wrapped.ContentHash,
		"source":      "ai",
	})
	a.eventBus.Emit("tree:changed", map[string]any{"workspaceId": updated.WorkspaceID})

	return wrapped, nil
}

// AppendToDocument appends content with SHA-256 optimistic locking, validates ue:// links
// when UE is online, and emits doc:external-update + tree:changed.
func (a *App) AppendToDocument(docID string, appendContent string, expectedHash string) (*models.DocumentWithHash, error) {
	if _, err := a.getValidatedDoc(docID); err != nil {
		return nil, err
	}
	updated, err := a.db.AppendToDocument(docID, appendContent, expectedHash)
	if err != nil {
		return nil, err
	}
	wrapped := a.wrapDocumentWithHash(updated, true)

	a.eventBus.Emit("doc:external-update", map[string]any{
		"docId":       updated.ID,
		"title":       updated.Title,
		"content":     updated.Content,
		"contentHash": wrapped.ContentHash,
		"source":      "ai",
	})
	a.eventBus.Emit("tree:changed", map[string]any{"workspaceId": updated.WorkspaceID})

	return wrapped, nil
}

// === UE Backlinks & Reference Rewriting ===

func (a *App) GetBacklinks(targetPath string, targetGUID string) ([]models.BacklinkResult, error) {
	ws, _ := a.db.GetActiveWorkspace()
	if ws == nil {
		return []models.BacklinkResult{}, nil
	}
	return a.db.GetBacklinks(ws.ID, targetPath, targetGUID)
}

func (a *App) RewriteUEReference(oldPath string, newPath string) ([]string, error) {
	ws, _ := a.db.GetActiveWorkspace()
	if ws == nil {
		return nil, fmt.Errorf("no active workspace")
	}
	updatedIDs, err := a.db.RewriteUEReference(ws.ID, oldPath, newPath)
	if err != nil {
		return nil, err
	}
	for _, docID := range updatedIDs {
		doc, getErr := a.db.GetDocument(docID)
		if getErr != nil || doc == nil {
			continue
		}
		a.eventBus.Emit("doc:external-update", map[string]any{
			"docId":       doc.ID,
			"title":       doc.Title,
			"content":     doc.Content,
			"contentHash": storage.ContentHash(doc.Content),
			"source":      "ue-rename",
		})
	}
	if len(updatedIDs) > 0 {
		a.eventBus.Emit("tree:changed", map[string]any{"workspaceId": ws.ID})
	}
	return updatedIDs, nil
}

func (a *App) RebuildUERefsIndex() error {
	return a.db.RebuildUERefsIndex()
}

// DeleteDocument deletes a page or folder (and its children) for everyone:
// anything published is moved to the Drive trash first, then the local copy
// is removed. Without the Drive step the page would stay visible to
// collaborators and the next sync would re-create it locally.
// If trashing fails, nothing is deleted locally so the user can retry.
func (a *App) DeleteDocument(id string) error {
	if _, err := a.getValidatedDoc(id); err != nil {
		return err
	}

	node, err := a.findTreeNode(id)
	if err != nil {
		return err
	}
	if trashIDs := driveIDsToTrash(node); len(trashIDs) > 0 {
		if a.driveClient == nil {
			return fmt.Errorf("sign in to delete published pages — they also need to be removed from Google Drive")
		}
		for _, fileID := range trashIDs {
			if err := a.driveClient.TrashFile(fileID); err != nil {
				return fmt.Errorf("couldn't remove it from Google Drive, so nothing was deleted (you may only have view access): %w", err)
			}
		}
	}

	return a.db.DeleteDocument(id)
}

// findTreeNode returns the subtree rooted at id within the active workspace.
func (a *App) findTreeNode(id string) (*models.TreeNode, error) {
	roots, err := a.GetDocumentTree()
	if err != nil {
		return nil, err
	}
	var walk func([]*models.TreeNode) *models.TreeNode
	walk = func(nodes []*models.TreeNode) *models.TreeNode {
		for _, n := range nodes {
			if n.Document.ID == id {
				return n
			}
			if found := walk(n.Children); found != nil {
				return found
			}
		}
		return nil
	}
	if n := walk(roots); n != nil {
		return n, nil
	}
	return nil, fmt.Errorf("document not found")
}

// driveIDsToTrash returns the Drive IDs of the topmost published items in a
// subtree. A published item's descendants are skipped because trashing a
// Drive folder already trashes its contents.
func driveIDsToTrash(node *models.TreeNode) []string {
	if node.Document.DriveFileID != "" {
		return []string{node.Document.DriveFileID}
	}
	var ids []string
	for _, child := range node.Children {
		ids = append(ids, driveIDsToTrash(child)...)
	}
	return ids
}

func (a *App) MoveDocument(id string, newParentID string) error {
	if _, err := a.getValidatedDoc(id); err != nil {
		return err
	}
	// Validate target parent also belongs to the active workspace
	if newParentID != "" {
		if _, err := a.getValidatedDoc(newParentID); err != nil {
			return fmt.Errorf("cannot move document to a different workspace")
		}
	}
	return a.db.MoveDocument(id, newParentID)
}

// validateDocWorkspace ensures a document belongs to the active workspace.
// Blocks access to workspace-scoped documents when no workspace is active,
// and prevents cross-workspace access when a workspace is active.
func (a *App) validateDocWorkspace(doc *models.Document) error {
	ws, _ := a.db.GetActiveWorkspace()
	if ws == nil {
		// No active workspace — block access to workspace-scoped documents
		if doc.WorkspaceID != "" {
			return fmt.Errorf("no active workspace")
		}
		return nil
	}
	if doc.WorkspaceID != "" && doc.WorkspaceID != ws.ID {
		return fmt.Errorf("document does not belong to the active workspace")
	}
	return nil
}

// getValidatedDoc retrieves a document and verifies it belongs to the active workspace.
func (a *App) getValidatedDoc(id string) (*models.Document, error) {
	doc, err := a.db.GetDocument(id)
	if err != nil {
		return nil, err
	}
	if err := a.validateDocWorkspace(doc); err != nil {
		return nil, err
	}
	return doc, nil
}

func (a *App) GetDocumentTree() ([]*models.TreeNode, error) {
	ws, _ := a.db.GetActiveWorkspace()
	wsID := ""
	if ws != nil {
		wsID = ws.ID
	}
	return a.db.GetDocumentTree(wsID)
}

// === Labels ===

func (a *App) GetLabels() ([]models.Label, error) {
	return a.db.GetLabels()
}

func (a *App) CreateLabel(name string, color string) (*models.Label, error) {
	return a.db.CreateLabel(name, color)
}

func (a *App) DeleteLabel(id string) error {
	return a.db.DeleteLabel(id)
}

func (a *App) SetDocumentLabels(docID string, labelIDs []string) error {
	if _, err := a.getValidatedDoc(docID); err != nil {
		return err
	}
	return a.db.SetDocumentLabels(docID, labelIDs)
}

func (a *App) GetDocumentLabels(docID string) ([]models.Label, error) {
	if _, err := a.getValidatedDoc(docID); err != nil {
		return nil, err
	}
	return a.db.GetDocumentLabels(docID)
}

// === Search ===

func (a *App) SearchDocuments(query string) ([]models.SearchResult, error) {
	ws, _ := a.db.GetActiveWorkspace()
	if ws == nil {
		return nil, fmt.Errorf("no active workspace")
	}
	return a.db.SearchDocuments(query, ws.ID)
}

// === Sync ===

// TriggerSync pulls published content from Drive (refresh only, no push) and prunes
// remote deletions. Emits sync:docs-updated with {updatedIds, deletedIds, detachedIds}.
func (a *App) TriggerSync() (*models.SyncResult, error) {
	if a.syncMgr == nil {
		return nil, fmt.Errorf("not signed in")
	}
	ws, err := a.db.GetActiveWorkspace()
	if err != nil || ws == nil {
		return nil, fmt.Errorf("no active workspace")
	}
	res, syncErr := a.syncMgr.SyncWorkspace(ws)
	if syncErr != nil {
		return nil, syncErr
	}

	if len(res.UpdatedIDs) > 0 || len(res.DeletedIDs) > 0 || len(res.DetachedIDs) > 0 {
		a.eventBus.Emit("sync:docs-updated", map[string]any{
			"updatedIds":  res.UpdatedIDs,
			"deletedIds":  res.DeletedIDs,
			"detachedIds": res.DetachedIDs,
		})
	}

	return res, nil
}

// CheckRemoteUpdates checks Google Drive read-only for teammate updates and emits collab:remote-updates.
func (a *App) CheckRemoteUpdates() (*models.RemoteUpdateSummary, error) {
	if a.syncMgr == nil {
		return nil, fmt.Errorf("not signed in")
	}
	ws, err := a.db.GetActiveWorkspace()
	if err != nil || ws == nil {
		return nil, fmt.Errorf("no active workspace")
	}
	summary, err := a.syncMgr.CheckRemoteUpdates(ws)
	if err != nil {
		return nil, err
	}
	a.eventBus.Emit("collab:remote-updates", summary)
	return summary, nil
}

// PublishDocument pushes a document (and its parent folders) to Google Drive after
// verifying that no collaborator has pushed a newer version since our last sync.
func (a *App) PublishDocument(docID string) (*models.Document, error) {
	return a.publishDocument(docID, false)
}

// ForcePublishDocument publishes a document to Google Drive, explicitly overwriting
// any newer remote version after the user has reviewed a conflict.
func (a *App) ForcePublishDocument(docID string) (*models.Document, error) {
	return a.publishDocument(docID, true)
}

// DiscardDraftAndPull discards unpublished local edits on a previously published
// document and pulls the latest version from Google Drive, resetting status to
// "published", clearing dirty state, and updating DriveModifiedAt.
func (a *App) DiscardDraftAndPull(docID string) (*models.Document, error) {
	if a.driveClient == nil {
		return nil, fmt.Errorf("not signed in")
	}
	doc, err := a.getValidatedDoc(docID)
	if err != nil {
		return nil, err
	}
	if doc.DriveFileID == "" {
		return nil, fmt.Errorf("document has not been published to Drive yet")
	}
	ws, err := a.db.GetActiveWorkspace()
	if err != nil || ws == nil {
		return nil, fmt.Errorf("no active workspace")
	}

	meta, err := a.driveClient.GetFileMetadata(doc.DriveFileID)
	if err != nil {
		return nil, fmt.Errorf("fetch Drive metadata: %w", err)
	}
	remoteContent, err := a.driveClient.DownloadFile(doc.DriveFileID)
	if err != nil {
		return nil, fmt.Errorf("download Drive file: %w", err)
	}
	remoteContent = drive.RewriteImagePaths(remoteContent, ws.ID)

	title := doc.Title
	if meta != nil && meta.Name != "" {
		title = strings.TrimSuffix(meta.Name, ".md")
	}

	if err := a.db.UpdateDocumentFromSync(doc.ID, title, remoteContent); err != nil {
		return nil, err
	}
	if err := a.db.SetDocumentStatus(doc.ID, "published"); err != nil {
		return nil, err
	}
	if meta != nil && !meta.ModifiedTime.IsZero() {
		if err := a.db.SetDriveModifiedAt(doc.ID, meta.ModifiedTime); err != nil {
			return nil, err
		}
	}
	if err := a.db.ClearDirty(doc.ID); err != nil {
		return nil, err
	}

	a.eventBus.Emit("tree:changed", map[string]any{"workspaceId": ws.ID})
	return a.db.GetDocument(docID)
}

func (a *App) publishDocument(docID string, force bool) (*models.Document, error) {
	if a.driveClient == nil {
		return nil, fmt.Errorf("not signed in")
	}
	doc, err := a.getValidatedDoc(docID)
	if err != nil {
		return nil, err
	}
	ws, err := a.db.GetActiveWorkspace()
	if err != nil || ws == nil {
		return nil, fmt.Errorf("no active workspace")
	}

	// Pre-publish conflict check: ensure we never silently clobber a teammate's newer Drive edit
	if !force && !doc.IsFolder && doc.DriveFileID != "" && doc.DriveModifiedAt != nil {
		meta, metaErr := a.driveClient.GetFileMetadata(doc.DriveFileID)
		if metaErr == nil && meta != nil && !meta.ModifiedTime.IsZero() {
			if meta.ModifiedTime.Truncate(time.Millisecond).After(doc.DriveModifiedAt.Truncate(time.Millisecond)) {
				remoteContent, _ := a.driveClient.DownloadFile(doc.DriveFileID)
				if remoteContent != "" {
					remoteContent = drive.RewriteImagePaths(remoteContent, ws.ID)
				}
				return nil, &models.PublishConflictError{
					DocumentID:        doc.ID,
					RemoteModifiedAt:  meta.ModifiedTime,
					LastModifyingUser: meta.LastModifyingUser,
					RemoteContent:     remoteContent,
				}
			}
		}
	}

	// Ensure parent folders exist on Drive (publish ancestors first)
	driveFolderID := ws.DriveFolderID
	if doc.ParentID != "" {
		driveFolderID, err = a.ensureParentFoldersPublished(doc.ParentID, ws)
		if err != nil {
			return nil, fmt.Errorf("publish parent folders: %w", err)
		}
	}

	targetDriveID := doc.DriveFileID
	if doc.IsFolder {
		// Publish folder
		if targetDriveID == "" {
			folder, err := a.driveClient.CreateFolder(doc.Title, driveFolderID)
			if err != nil {
				return nil, fmt.Errorf("create Drive folder: %w", err)
			}
			targetDriveID = folder.ID
			a.db.SetDriveFileID(doc.ID, folder.ID)
		}
	} else {
		// Publish document
		fileName := doc.Title + ".md"
		if targetDriveID == "" {
			fileID, err := a.driveClient.CreateFile(fileName, driveFolderID, doc.Content)
			if err != nil {
				return nil, fmt.Errorf("create Drive file: %w", err)
			}
			targetDriveID = fileID
			a.db.SetDriveFileID(doc.ID, fileID)
		} else {
			if err := a.driveClient.UpdateFile(targetDriveID, fileName, doc.Content); err != nil {
				return nil, fmt.Errorf("update Drive file: %w", err)
			}
		}
	}

	// Record Drive's authoritative modifiedTime (falling back to local UTC) to avoid clock-skew conflicts
	modTime := time.Now().UTC()
	if targetDriveID != "" {
		if meta, metaErr := a.driveClient.GetFileMetadata(targetDriveID); metaErr == nil && meta != nil && !meta.ModifiedTime.IsZero() {
			modTime = meta.ModifiedTime
		}
	}

	// Mark as published
	a.db.SetDocumentStatus(doc.ID, "published")
	a.db.SetDriveModifiedAt(doc.ID, modTime)
	a.db.ClearDirty(doc.ID)

	// Upload any images referenced in the content that haven't been synced
	if !doc.IsFolder {
		a.publishReferencedImages(doc.Content, ws)
	}

	return a.db.GetDocument(docID)
}

// ensureParentFoldersPublished walks up the parent chain and creates any
// unpublished folders on Drive. Returns the Drive folder ID of the immediate parent.
func (a *App) ensureParentFoldersPublished(parentID string, ws *models.Workspace) (string, error) {
	parent, err := a.db.GetDocument(parentID)
	if err != nil {
		return ws.DriveFolderID, nil
	}

	// If parent already has a DriveFileID, use it
	if parent.DriveFileID != "" {
		return parent.DriveFileID, nil
	}

	// Recurse to grandparent first
	grandparentDriveFolderID := ws.DriveFolderID
	if parent.ParentID != "" {
		grandparentDriveFolderID, err = a.ensureParentFoldersPublished(parent.ParentID, ws)
		if err != nil {
			return "", err
		}
	}

	// Create this folder on Drive
	folder, err := a.driveClient.CreateFolder(parent.Title, grandparentDriveFolderID)
	if err != nil {
		return "", err
	}
	a.db.SetDriveFileID(parent.ID, folder.ID)
	a.db.SetDocumentStatus(parent.ID, "published")
	return folder.ID, nil
}

// publishReferencedImages uploads any local-only images to Drive's assets folder.
// Called during PublishDocument to ensure all embedded images are available on Drive.
func (a *App) publishReferencedImages(content string, ws *models.Workspace) {
	// Upload all unsynced images for this workspace
	unsynced, err := a.db.GetUnsyncedImages(ws.ID)
	if err != nil || len(unsynced) == 0 {
		return
	}

	dataDir, err := a.effectiveAppDataDir()
	if err != nil {
		fmt.Fprintf(os.Stderr, "publishReferencedImages: appDataDir error: %v\n", err)
		return
	}

	assetsFolderID, err := a.driveClient.EnsureFolder(ws.DriveFolderID, "assets")
	if err != nil {
		fmt.Fprintf(os.Stderr, "publishReferencedImages: EnsureFolder error: %v\n", err)
		return
	}

	for _, img := range unsynced {
		imgPath := filepath.Join(dataDir, "image_cache", ws.ID, img.Filename)
		data, err := os.ReadFile(imgPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "publishReferencedImages: read %s error: %v\n", imgPath, err)
			continue
		}
		driveFileID, err := a.driveClient.UploadBinaryFile(img.Filename, assetsFolderID, data)
		if err != nil {
			fmt.Fprintf(os.Stderr, "publishReferencedImages: upload %s error: %v\n", img.Filename, err)
			continue
		}
		a.db.SetImageDriveFileID(img.ID, driveFileID)

		// Clean up local file — it's on Drive now.
		// The middleware will re-download on-demand if needed.
		//
		// Safety: verify the path is strictly inside our image_cache dir
		// before deleting. This prevents any path traversal bug from
		// deleting files outside the app's data directory.
		absCacheRoot, _ := filepath.Abs(filepath.Join(dataDir, "image_cache"))
		absImgPath, _ := filepath.Abs(imgPath)
		if absCacheRoot != "" && absImgPath != "" &&
			strings.HasPrefix(absImgPath, absCacheRoot+string(filepath.Separator)) &&
			!strings.Contains(img.Filename, "..") {
			os.Remove(absImgPath)
		}
	}
}

// imagePathRe is used by publishReferencedImages to find image refs in content.
var imagePathRe = regexp.MustCompile(`/images/[a-f0-9][-a-f0-9]*/[^\s)]+`)

func (a *App) GetSyncStatus() (*models.SyncStatus, error) {
	if a.syncMgr == nil {
		return &models.SyncStatus{State: "idle", Message: "Not connected"}, nil
	}
	status := a.syncMgr.GetStatus()
	return &status, nil
}

// === Collaboration ===

func (a *App) ShareWorkspace(workspaceID string, email string, role string) error {
	if a.driveClient == nil {
		return fmt.Errorf("not signed in")
	}
	// Validate role against allowlist — only "reader" and "writer" are permitted
	if role != "reader" && role != "writer" {
		return fmt.Errorf("invalid role %q: must be 'reader' or 'writer'", role)
	}
	ws, err := a.db.GetActiveWorkspace()
	if err != nil || ws == nil {
		return fmt.Errorf("no active workspace")
	}
	if ws.ID != workspaceID {
		return fmt.Errorf("workspace mismatch")
	}

	perm, err := a.driveClient.AddPermission(ws.DriveFolderID, email, role)
	if err != nil {
		return err
	}

	// Cache locally
	member := &models.WorkspaceMember{
		WorkspaceID:  workspaceID,
		Email:        email,
		Role:         role,
		DisplayName:  perm.DisplayName,
		PermissionID: perm.Id,
	}
	return a.db.UpsertWorkspaceMember(member)
}

func (a *App) GetWorkspaceMembers(workspaceID string) ([]models.WorkspaceMember, error) {
	// Enforce active workspace boundary — never leak members from other workspaces
	ws, err := a.db.GetActiveWorkspace()
	if err != nil || ws == nil {
		return nil, fmt.Errorf("no active workspace")
	}
	if ws.ID != workspaceID {
		return nil, fmt.Errorf("workspace mismatch")
	}

	if a.driveClient == nil {
		return a.db.GetWorkspaceMembers(workspaceID)
	}

	// Fetch fresh from Drive and cache
	perms, err := a.driveClient.ListPermissions(ws.DriveFolderID)
	if err != nil {
		return a.db.GetWorkspaceMembers(workspaceID)
	}

	for _, p := range perms {
		if p.Type != "user" {
			continue
		}
		member := &models.WorkspaceMember{
			WorkspaceID:  workspaceID,
			Email:        p.EmailAddress,
			Role:         p.Role,
			DisplayName:  p.DisplayName,
			PermissionID: p.Id,
		}
		a.db.UpsertWorkspaceMember(member)
	}

	return a.db.GetWorkspaceMembers(workspaceID)
}

func (a *App) RemoveWorkspaceMember(workspaceID string, email string) error {
	if a.driveClient == nil {
		return fmt.Errorf("not signed in")
	}

	// Validate workspace boundary first — prevent cross-workspace permission removal
	ws, err := a.db.GetActiveWorkspace()
	if err != nil || ws == nil {
		return fmt.Errorf("no active workspace")
	}
	if ws.ID != workspaceID {
		return fmt.Errorf("workspace mismatch")
	}

	members, err := a.db.GetWorkspaceMembers(workspaceID)
	if err != nil {
		return err
	}

	for _, m := range members {
		if m.Email == email && m.PermissionID != "" {
			if err := a.driveClient.RemovePermission(ws.DriveFolderID, m.PermissionID); err != nil {
				return err
			}
			break
		}
	}

	return a.db.DeleteWorkspaceMember(workspaceID, email)
}

// === Version History ===

func (a *App) GetVersionHistory(docID string) ([]models.Revision, error) {
	if a.driveClient == nil {
		return nil, fmt.Errorf("not signed in")
	}
	doc, err := a.getValidatedDoc(docID)
	if err != nil {
		return nil, err
	}
	if doc.DriveFileID == "" {
		return nil, fmt.Errorf("document has not been synced to Drive yet")
	}
	return a.driveClient.ListRevisions(doc.DriveFileID)
}

func (a *App) PreviewRevision(docID string, revisionID string) (string, error) {
	if a.driveClient == nil {
		return "", fmt.Errorf("not signed in")
	}
	doc, err := a.getValidatedDoc(docID)
	if err != nil {
		return "", err
	}
	if doc.DriveFileID == "" {
		return "", fmt.Errorf("document has not been synced to Drive yet")
	}
	return a.driveClient.DownloadRevision(doc.DriveFileID, revisionID)
}

func (a *App) RestoreVersion(docID string, revisionID string) (*models.Document, error) {
	content, err := a.PreviewRevision(docID, revisionID)
	if err != nil {
		return nil, err
	}
	doc, err := a.db.GetDocument(docID)
	if err != nil {
		return nil, err
	}
	// Use the workspace-guarded UpdateDocument instead of a.db.UpdateDocument directly
	return a.UpdateDocument(docID, doc.Title, content)
}

// === Export ===

func (a *App) ExportWorkspace() (string, error) {
	if !a.isWails || a.ctx == nil {
		return "", fmt.Errorf("directory picker unavailable in headless mode — use ExportWorkspaceToDir")
	}
	destPath, err := wailsRuntime.OpenDirectoryDialog(a.ctx, wailsRuntime.OpenDialogOptions{
		Title: "Choose Export Destination",
	})
	if err != nil {
		return "", err
	}
	if destPath == "" {
		return "", fmt.Errorf("no folder selected")
	}
	return a.ExportWorkspaceToDir(destPath)
}

// ExportWorkspaceToDir exports the active workspace directly into destPath (for UE embedded / headless mode).
func (a *App) ExportWorkspaceToDir(destPath string) (string, error) {
	destPath = strings.TrimSpace(destPath)
	if destPath == "" {
		return "", fmt.Errorf("no destination folder provided")
	}

	ws, err := a.db.GetActiveWorkspace()
	if err != nil || ws == nil {
		return "", fmt.Errorf("no active workspace")
	}

	// Sanitize workspace name to prevent path traversal
	safeName := filepath.Base(ws.Name)
	if safeName == "." || safeName == ".." || safeName == "" {
		safeName = "HexNote-Export"
	}
	exportDir := filepath.Join(destPath, safeName)
	if err := export.ExportWorkspace(a.db, ws.ID, exportDir); err != nil {
		return "", err
	}

	return exportDir, nil
}

// === Settings ===

func (a *App) GetSettings() (*models.Settings, error) {
	s, err := a.db.GetSettings()
	if err != nil {
		return nil, err
	}
	return &s, nil
}

func (a *App) UpdateSettings(syncIntervalSecs int, theme string, autoSaveDelaySecs int) (*models.Settings, error) {
	s := models.Settings{
		SyncIntervalSecs:  syncIntervalSecs,
		Theme:             theme,
		AutoSaveDelaySecs: autoSaveDelaySecs,
	}
	if err := a.db.UpdateSettings(s); err != nil {
		return nil, err
	}
	a.eventBus.Emit("settings:changed", s)
	return &s, nil
}

// === Image Upload ===

func (a *App) UploadImage(base64Data string, filename string) (string, error) {
	ws, err := a.db.GetActiveWorkspace()
	if err != nil || ws == nil {
		return "", fmt.Errorf("no active workspace")
	}

	dataDir, err := a.effectiveAppDataDir()
	if err != nil {
		return "", err
	}

	// Sanitize filename: strip path separators, use only the base name
	safeFilename := filepath.Base(filename)
	safeFilename = strings.ReplaceAll(safeFilename, "..", "")
	safeFilename = strings.ReplaceAll(safeFilename, "/", "")
	safeFilename = strings.ReplaceAll(safeFilename, "\\", "")
	if safeFilename == "" || safeFilename == "." {
		safeFilename = "image.png"
	}

	// Ensure filename has an extension
	if filepath.Ext(safeFilename) == "" {
		safeFilename += ".png"
	}

	// Generate unique filename — avoid doubling the img- prefix when the
	// editor pastes an already-uploaded image (blob name = "img-foo.jpg").
	dashName := strings.ReplaceAll(safeFilename, " ", "-")
	var id string
	if strings.HasPrefix(dashName, "img-") {
		id = dashName
	} else {
		id = "img-" + dashName
	}
	asset, _ := a.db.GetImageAsset(ws.ID, id)
	if asset != nil {
		// Already exists, reuse the name
		return "/images/" + ws.ID + "/" + id, nil
	}

	// Decode base64
	data, err := base64.StdEncoding.DecodeString(base64Data)
	if err != nil {
		return "", fmt.Errorf("decode image: %w", err)
	}

	// Save to local cache
	cacheDir := filepath.Join(dataDir, "image_cache", ws.ID)
	if err := os.MkdirAll(cacheDir, 0700); err != nil {
		return "", fmt.Errorf("create cache dir: %w", err)
	}
	// Tighten permissions on existing directories — MkdirAll is a no-op on existing dirs
	if err := os.Chmod(cacheDir, 0700); err != nil {
		return "", fmt.Errorf("set cache dir permissions: %w", err)
	}

	localPath := filepath.Join(cacheDir, id)
	// Verify the resolved path stays inside the cache directory
	absPath, err := filepath.Abs(localPath)
	absCacheDir, _ := filepath.Abs(cacheDir)
	if err != nil || absCacheDir == "" || !strings.HasPrefix(absPath, absCacheDir+string(filepath.Separator)) {
		return "", fmt.Errorf("invalid image filename")
	}

	// File-level dedup: if a file with the same name already exists on disk
	// AND it's already been uploaded to Drive, skip entirely.
	if _, statErr := os.Stat(localPath); statErr == nil {
		existingAsset, _ := a.db.GetImageAsset(ws.ID, id)
		if existingAsset != nil && existingAsset.DriveFileID != "" {
			// Fully deduped — on disk AND on Drive
			return "/images/" + ws.ID + "/" + id, nil
		}
		// On disk but not yet on Drive — still need to upload (fall through)
		if existingAsset == nil {
			a.db.CreateImageAsset(ws.ID, id)
		}
	} else {
		// Not on disk — write it
		if err := os.WriteFile(localPath, data, 0644); err != nil {
			return "", fmt.Errorf("write image cache: %w", err)
		}
		a.db.CreateImageAsset(ws.ID, id)
	}

	// Images stay local until the document is published.
	// PublishDocument calls publishReferencedImages to upload them to Drive.
	return "/images/" + ws.ID + "/" + id, nil
}

// === Debug ===

func (a *App) DumpLogs(logs string) (string, error) {
	dataDir, err := a.effectiveAppDataDir()
	if err != nil {
		return "", err
	}
	logFile := filepath.Join(dataDir, "frontend.log")
	err = os.WriteFile(logFile, []byte(logs), 0600)
	if err != nil {
		return "", err
	}
	return logFile, nil
}

// Helpers

func appDataDir() (string, error) {
	configDir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(configDir, "HexNote"), nil
}

// parseDriveFolderID extracts a folder ID from a Google Drive URL or raw ID string.
// Supports: https://drive.google.com/drive/folders/FOLDER_ID?... or just FOLDER_ID
func parseDriveFolderID(input string) string {
	input = strings.TrimSpace(input)
	if input == "" {
		return ""
	}
	// Try to extract from URL: .../folders/FOLDER_ID
	const marker = "/folders/"
	if idx := strings.Index(input, marker); idx >= 0 {
		id := input[idx+len(marker):]
		// Strip query params or hash
		for _, sep := range []string{"?", "#", "/"} {
			if i := strings.Index(id, sep); i >= 0 {
				id = id[:i]
			}
		}
		return id
	}
	// If no URL pattern, treat entire input as a raw folder ID (no spaces/slashes)
	if !strings.Contains(input, "/") && !strings.Contains(input, " ") {
		return input
	}
	return ""
}
