package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"hexnote/internal/drive"
	"hexnote/internal/models"
	"hexnote/internal/server"

	googledrive "google.golang.org/api/drive/v3"
)

func node(id, driveID string, children ...*models.TreeNode) *models.TreeNode {
	return &models.TreeNode{
		Document: models.Document{ID: id, DriveFileID: driveID},
		Children: children,
	}
}

// TestDriveIDsToTrash locks in which Drive items a delete must trash: the
// topmost published item of each branch (trashing a Drive folder trashes its
// contents), and nothing for never-published drafts.
func TestDriveIDsToTrash(t *testing.T) {
	tests := []struct {
		name string
		root *models.TreeNode
		want []string
	}{
		{"unpublished draft", node("a", ""), nil},
		{"published page", node("a", "d-a"), []string{"d-a"}},
		{"published folder skips its children", node("f", "d-f", node("a", "d-a"), node("b", "")), []string{"d-f"}},
		{"local folder collects published descendants",
			node("f", "", node("a", "d-a"), node("g", "", node("b", "d-b"), node("c", ""))),
			[]string{"d-a", "d-b"}},
		{"local folder of drafts", node("f", "", node("a", ""), node("b", "")), nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := driveIDsToTrash(tt.root); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("driveIDsToTrash() = %v, want %v", got, tt.want)
			}
		})
	}
}

type fakeDriveClient struct {
	meta         map[string]*models.FileMetadata
	contents     map[string]string
	folders      map[string][]*googledrive.File
	updateCalled int
	createCalled int
}

func (f *fakeDriveClient) ListFiles(folderID string) ([]*googledrive.File, error) {
	return f.folders[folderID], nil
}
func (f *fakeDriveClient) DownloadFile(fileID string) (string, error) {
	return f.contents[fileID], nil
}
func (f *fakeDriveClient) DownloadBinaryData(fileID string) ([]byte, error) { return nil, nil }
func (f *fakeDriveClient) GetUserEmail() (string, error)                    { return "dev@example.com", nil }
func (f *fakeDriveClient) ListFolders(string) ([]models.DriveFolder, error) { return nil, nil }
func (f *fakeDriveClient) CreateFolder(name, _ string) (*models.DriveFolder, error) {
	return &models.DriveFolder{ID: "drv-folder-" + name, Name: name}, nil
}
func (f *fakeDriveClient) SearchSharedFolders(string) ([]models.DriveFolder, error) { return nil, nil }
func (f *fakeDriveClient) GetFolderByID(id string) (*models.DriveFolder, error) {
	return &models.DriveFolder{ID: id, Name: "Folder"}, nil
}
func (f *fakeDriveClient) CreateFile(name, _, content string) (string, error) {
	f.createCalled++
	id := "drv-new-1"
	f.contents[id] = content
	return id, nil
}
func (f *fakeDriveClient) UpdateFile(fileID, _, content string) error {
	f.updateCalled++
	f.contents[fileID] = content
	return nil
}
func (f *fakeDriveClient) UploadBinaryFile(string, string, []byte) (string, error) { return "img-1", nil }
func (f *fakeDriveClient) EnsureFolder(string, string) (string, error)             { return "assets-1", nil }
func (f *fakeDriveClient) TrashFile(string) error                                  { return nil }
func (f *fakeDriveClient) GetFileMetadata(fileID string) (*models.FileMetadata, error) {
	if m, ok := f.meta[fileID]; ok {
		return m, nil
	}
	return nil, fmt.Errorf("not found")
}
func (f *fakeDriveClient) AddPermission(string, string, string) (*googledrive.Permission, error) {
	return nil, nil
}
func (f *fakeDriveClient) ListPermissions(string) ([]*googledrive.Permission, error) { return nil, nil }
func (f *fakeDriveClient) RemovePermission(string, string) error                     { return nil }
func (f *fakeDriveClient) ListRevisions(string) ([]models.Revision, error)           { return nil, nil }
func (f *fakeDriveClient) DownloadRevision(string, string) (string, error)           { return "", nil }

func newTestApp(t *testing.T) (*App, string) {
	t.Helper()
	dir := t.TempDir()
	a := NewApp()
	if err := a.initCore(context.Background(), dir, false); err != nil {
		t.Fatalf("initCore: %v", err)
	}
	t.Cleanup(func() { a.shutdown(context.Background()) })
	return a, dir
}

func TestPublishConflictAndForcePublish(t *testing.T) {
	a, dir := newTestApp(t)
	ws, _ := a.CreateWorkspace("Collab Wiki", "drive-root")

	baseTime := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	newerTime := baseTime.Add(5 * time.Minute)

	fake := &fakeDriveClient{
		meta: map[string]*models.FileMetadata{
			"drv-doc-1": {
				ID:                "drv-doc-1",
				Name:              "Design.md",
				ModifiedTime:      newerTime,
				LastModifyingUser: "Alice",
			},
		},
		contents: map[string]string{
			"drv-doc-1": "Alice's newer content on Drive",
		},
		folders: map[string][]*googledrive.File{},
	}
	a.driveClient = fake
	a.syncMgr = drive.NewSyncManager(fake, a.db, dir)

	doc, _ := a.CreateDocument("Design", "", false)
	_, _ = a.UpdateDocument(doc.ID, "Design", "Bob's local edits")
	_ = a.db.SetDriveFileID(doc.ID, "drv-doc-1")
	_ = a.db.SetDriveModifiedAt(doc.ID, baseTime)

	// PublishDocument must detect conflict and NOT overwrite Drive
	_, err := a.PublishDocument(doc.ID)
	var conflict *models.PublishConflictError
	if !errors.As(err, &conflict) {
		t.Fatalf("expected PublishConflictError, got %v", err)
	}
	if fake.updateCalled != 0 {
		t.Errorf("UpdateFile should not be called on conflict, called %d times", fake.updateCalled)
	}
	if conflict.LastModifyingUser != "Alice" || conflict.RemoteContent != "Alice's newer content on Drive" {
		t.Errorf("unexpected conflict payload: %+v", conflict)
	}
	if !strings.HasPrefix(conflict.Error(), "PUBLISH_CONFLICT:") {
		t.Errorf("expected PUBLISH_CONFLICT prefix for Wails mode, got %q", conflict.Error())
	}

	// ForcePublishDocument explicitly overwrites Drive and marks published
	afterForce := newerTime.Add(1 * time.Minute)
	fake.meta["drv-doc-1"].ModifiedTime = afterForce
	pubDoc, err := a.ForcePublishDocument(doc.ID)
	if err != nil {
		t.Fatalf("ForcePublishDocument: %v", err)
	}
	if fake.updateCalled != 1 {
		t.Errorf("expected UpdateFile called once, got %d", fake.updateCalled)
	}
	if pubDoc.Status != "published" || pubDoc.IsDirty {
		t.Errorf("expected published clean doc after force publish, got %+v", pubDoc)
	}
	if fake.contents["drv-doc-1"] != "Bob's local edits" {
		t.Errorf("Drive content not updated: %q", fake.contents["drv-doc-1"])
	}
	_ = ws
}

func TestExternalUpdateEventsLinkValidationAndExportHeadless(t *testing.T) {
	a, dir := newTestApp(t)
	ws, _ := a.CreateWorkspace("UE Wiki", "drive-ue-1")

	// Start mock UE validation endpoint
	const ueTok = "ue-tok"
	mockUE := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/ue/validate-links" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"results":[{"uri":"ue://asset/Game/BP_Hero","valid":true},{"uri":"ue://asset/Game/Missing","valid":false,"reason":"not found"}]}`))
			return
		}
		if r.URL.Path == "/ue/navigate" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer mockUE.Close()
	var uePort int
	_, _ = fmt.Sscanf(mockUE.URL, "http://127.0.0.1:%d", &uePort)
	_ = os.MkdirAll(server.UEInstancesDir(dir), 0700)
	instData, _ := json.Marshal(models.UEInstance{
		ProjectName:            "TestUE",
		Port:                   uePort,
		Token:                  ueTok,
		PID:                    os.Getpid(),
		WorkspaceDriveFolderID: ws.DriveFolderID,
	})
	_ = os.WriteFile(filepath.Join(server.UEInstancesDir(dir), "test.json"), instData, 0600)

	// Capture EventBus emissions
	var events []string
	unsub := a.eventBus.Subscribe(func(event string, data any) {
		events = append(events, event)
	})
	defer unsub()

	created, err := a.CreateDocumentWithContent(
		"Hero",
		"",
		"Gameplay/Characters",
		"## Overview\n\nValid [Hero](ue://asset/Game/BP_Hero) and broken [Missing](ue://asset/Game/Missing).",
		false,
		"ai",
	)
	if err != nil {
		t.Fatalf("CreateDocumentWithContent: %v", err)
	}
	if created.Status != "draft" {
		t.Errorf("expected draft status, got %q", created.Status)
	}
	if len(created.LinkValidation) != 2 || !created.LinkValidation[0].Valid || created.LinkValidation[1].Valid {
		t.Errorf("expected UE link validation results, got %+v", created.LinkValidation)
	}

	// UpdateDocumentExternal with matching hash emits doc:external-update + tree:changed
	updated, err := a.UpdateDocumentExternal(created.ID, "", "## Overview\n\nUpdated [Hero](ue://asset/Game/BP_Hero).", created.ContentHash, "ai")
	if err != nil {
		t.Fatalf("UpdateDocumentExternal: %v", err)
	}
	if updated.ContentHash == created.ContentHash {
		t.Error("expected content hash to change after update")
	}

	foundExternal := false
	foundTree := false
	for _, ev := range events {
		if ev == "doc:external-update" {
			foundExternal = true
		}
		if ev == "tree:changed" {
			foundTree = true
		}
	}
	if !foundExternal || !foundTree {
		t.Errorf("expected doc:external-update and tree:changed events, got %v", events)
	}

	// Headless ExportWorkspace must fail cleanly; ExportWorkspaceToDir must succeed
	if _, err := a.ExportWorkspace(); err == nil {
		t.Error("expected ExportWorkspace() to error in headless mode")
	}
	exportTarget := t.TempDir()
	outDir, err := a.ExportWorkspaceToDir(exportTarget)
	if err != nil {
		t.Fatalf("ExportWorkspaceToDir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "Gameplay", "Characters", "Hero.md")); err != nil {
		t.Errorf("expected exported markdown file at %s: %v", outDir, err)
	}

	// Test --open-uri ue:// forwarding
	if err := handleOpenURI(dir, "ue://asset/Game/BP_Hero"); err != nil {
		t.Fatalf("handleOpenURI ue:// failed: %v", err)
	}
}

func TestDiscardDraftAndPullResolvesConflict(t *testing.T) {
	a, dir := newTestApp(t)
	ws, _ := a.CreateWorkspace("Collab Wiki", "drive-root")

	baseTime := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	remoteTime := baseTime.Add(10 * time.Minute)

	fake := &fakeDriveClient{
		meta: map[string]*models.FileMetadata{
			"drv-doc-9": {
				ID:                "drv-doc-9",
				Name:              "LevelGuide.md",
				ModifiedTime:      remoteTime,
				LastModifyingUser: "Alice",
			},
		},
		contents: map[string]string{
			"drv-doc-9": "Alice's version ![img](/images/11111111-2222-3333-4444-555555555555/img-map.png)",
		},
		folders: map[string][]*googledrive.File{},
	}
	a.driveClient = fake
	a.syncMgr = drive.NewSyncManager(fake, a.db, dir)

	doc, _ := a.CreateDocument("OldTitle", "", false)
	_, _ = a.UpdateDocument(doc.ID, "OldTitle", "Bob's conflicting draft")
	_ = a.db.SetDriveFileID(doc.ID, "drv-doc-9")
	_ = a.db.SetDriveModifiedAt(doc.ID, baseTime)

	// Confirm PublishDocument hits conflict first
	var pubConflict *models.PublishConflictError
	if _, err := a.PublishDocument(doc.ID); !errors.As(err, &pubConflict) {
		t.Fatalf("expected PublishConflictError, got %v", err)
	}

	var events []string
	unsub := a.eventBus.Subscribe(func(event string, data any) {
		events = append(events, event)
	})
	defer unsub()

	// Pull Theirs & Discard Mine via DiscardDraftAndPull
	pulled, err := a.DiscardDraftAndPull(doc.ID)
	if err != nil {
		t.Fatalf("DiscardDraftAndPull: %v", err)
	}
	if pulled.Status != "published" || pulled.IsDirty {
		t.Errorf("expected published & clean doc, got status=%q dirty=%v", pulled.Status, pulled.IsDirty)
	}
	if pulled.Title != "LevelGuide" {
		t.Errorf("Title = %q, want %q", pulled.Title, "LevelGuide")
	}
	wantContent := "Alice's version ![img](/images/" + ws.ID + "/img-map.png)"
	if pulled.Content != wantContent {
		t.Errorf("Content = %q, want %q", pulled.Content, wantContent)
	}
	if pulled.DriveModifiedAt == nil || !pulled.DriveModifiedAt.Equal(remoteTime) {
		t.Errorf("DriveModifiedAt = %v, want %v", pulled.DriveModifiedAt, remoteTime)
	}

	sawTreeChanged := false
	for _, ev := range events {
		if ev == "tree:changed" {
			sawTreeChanged = true
		}
	}
	if !sawTreeChanged {
		t.Errorf("expected tree:changed event, got %v", events)
	}

	// Subsequent local edit + PublishDocument must now succeed cleanly without conflict loop
	_, _ = a.UpdateDocument(doc.ID, "LevelGuide", pulled.Content+"\n\nBob's follow-up")
	afterPub, err := a.PublishDocument(doc.ID)
	if err != nil {
		t.Fatalf("PublishDocument after DiscardDraftAndPull should succeed, got %v", err)
	}
	if afterPub.Status != "published" || fake.updateCalled != 1 {
		t.Errorf("expected clean publish, status=%q updateCalled=%d", afterPub.Status, fake.updateCalled)
	}
}
