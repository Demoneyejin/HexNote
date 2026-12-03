package drive

import (
	"fmt"
	"testing"
	"time"

	"hexnote/internal/storage"

	googledrive "google.golang.org/api/drive/v3"
)

type mockDriveSyncClient struct {
	folders       map[string][]*googledrive.File
	contents      map[string]string
	listErr       map[string]error
	downloadCalls int
}

func (m *mockDriveSyncClient) ListFiles(folderID string) ([]*googledrive.File, error) {
	if err, ok := m.listErr[folderID]; ok && err != nil {
		return nil, err
	}
	return m.folders[folderID], nil
}

func (m *mockDriveSyncClient) DownloadFile(fileID string) (string, error) {
	m.downloadCalls++
	c, ok := m.contents[fileID]
	if !ok {
		return "", fmt.Errorf("file %s not found", fileID)
	}
	return c, nil
}

func (m *mockDriveSyncClient) DownloadBinaryData(fileID string) ([]byte, error) {
	return []byte("png"), nil
}

// GetFileInfo reports every folder as readable and not trashed, so files
// missing from a listing count as remote deletions.
func (m *mockDriveSyncClient) GetFileInfo(fileID string) (*FileInfo, error) {
	return &FileInfo{Name: fileID}, nil
}

func (m *mockDriveSyncClient) TrashFile(fileID string) error {
	return nil
}

func TestSyncWorkspacePullPruneAndPreserveDrafts(t *testing.T) {
	dir := t.TempDir()
	db, err := storage.NewDatabase(dir)
	if err != nil {
		t.Fatalf("NewDatabase: %v", err)
	}
	defer db.Close()

	ws, err := db.CreateWorkspace("Team Wiki", "drive-root")
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}

	t1 := "2026-12-01T10:00:00.512Z"
	t2 := "2026-12-01T11:00:00.250Z"

	mock := &mockDriveSyncClient{
		folders: map[string][]*googledrive.File{
			"drive-root": {
				{Id: "f-keep", Name: "Keep.md", MimeType: "text/markdown", ModifiedTime: t1},
				{Id: "f-del-pub", Name: "DeleteMe.md", MimeType: "text/markdown", ModifiedTime: t1},
				{Id: "f-del-draft", Name: "EditedLocally.md", MimeType: "text/markdown", ModifiedTime: t1},
				{Id: "dir-with-draft", Name: "FolderWithDraft", MimeType: "application/vnd.google-apps.folder", ModifiedTime: t1},
				{Id: "dir-empty-pub", Name: "EmptyFolder", MimeType: "application/vnd.google-apps.folder", ModifiedTime: t1},
			},
			"dir-with-draft": {},
			"dir-empty-pub":  {},
		},
		contents: map[string]string{
			"f-keep":      "Keep v1 [Hero](ue://asset/Game/BP_Hero)",
			"f-del-pub":   "Will be deleted remotely",
			"f-del-draft": "Original published content",
		},
	}

	sm := NewSyncManager(mock, db, dir)

	// 1. Initial sync pulls all 5 items
	res1, err := sm.SyncWorkspace(ws)
	if err != nil {
		t.Fatalf("initial SyncWorkspace: %v", err)
	}
	if len(res1.UpdatedIDs) != 5 || len(res1.DeletedIDs) != 0 || len(res1.DetachedIDs) != 0 {
		t.Fatalf("unexpected initial SyncResult: %+v", res1)
	}

	// Verify millisecond DriveModifiedAt round-trip does NOT trigger false re-download
	mock.downloadCalls = 0
	resNoop, err := sm.SyncWorkspace(ws)
	if err != nil {
		t.Fatalf("noop SyncWorkspace: %v", err)
	}
	if len(resNoop.UpdatedIDs) != 0 || mock.downloadCalls != 0 {
		t.Fatalf("expected 0 updates and 0 downloads on unchanged sub-second timestamps, got res=%+v downloads=%d", resNoop, mock.downloadCalls)
	}

	// Make EditedLocally a local draft, and add a local draft child inside FolderWithDraft
	editedDoc, _ := db.GetDocumentByDriveFileID(ws.ID, "f-del-draft")
	_, _ = db.UpdateDocument(editedDoc.ID, editedDoc.Title, "My precious local draft edits")

	folderWithDraft, _ := db.GetDocumentByDriveFileID(ws.ID, "dir-with-draft")
	childDraft, _ := db.CreateDocument("Unpublished Child", folderWithDraft.ID, ws.ID, false)
	_, _ = db.UpdateDocument(childDraft.ID, "Unpublished Child", "Draft content")

	// Remote teammate updates Keep.md, deletes DeleteMe.md, EditedLocally.md, FolderWithDraft, EmptyFolder
	mock.folders["drive-root"] = []*googledrive.File{
		{Id: "f-keep", Name: "Keep.md", MimeType: "text/markdown", ModifiedTime: t2},
	}
	mock.contents["f-keep"] = "Keep v2 from teammate"

	// 2. CheckRemoteUpdates must be read-only (0 DownloadFile calls) and report changes
	mock.downloadCalls = 0
	summary, err := sm.CheckRemoteUpdates(ws)
	if err != nil {
		t.Fatalf("CheckRemoteUpdates: %v", err)
	}
	if mock.downloadCalls != 0 {
		t.Errorf("CheckRemoteUpdates called DownloadFile %d times, want 0", mock.downloadCalls)
	}
	// Keep (updated) + DeleteMe (remotely deleted published) = 2
	if summary.Count != 2 {
		t.Errorf("CheckRemoteUpdates count = %d (titles=%v), want 2", summary.Count, summary.Titles)
	}

	// 3. Second sync applies remote update + prunes deletions + detaches drafts safely
	res2, err := sm.SyncWorkspace(ws)
	if err != nil {
		t.Fatalf("second SyncWorkspace: %v", err)
	}
	if len(res2.UpdatedIDs) != 1 {
		t.Errorf("expected 1 updated doc (Keep), got %v", res2.UpdatedIDs)
	}
	if len(res2.DeletedIDs) != 2 {
		t.Errorf("expected 2 deleted docs (DeleteMe + EmptyFolder), got %v", res2.DeletedIDs)
	}
	if len(res2.DetachedIDs) != 2 {
		t.Errorf("expected 2 detached items (EditedLocally + FolderWithDraft), got %v", res2.DetachedIDs)
	}

	// DeleteMe must be gone
	if delDoc, _ := db.GetDocumentByDriveFileID(ws.ID, "f-del-pub"); delDoc != nil {
		t.Error("expected published DeleteMe to be pruned from local DB")
	}
	// EditedLocally must survive as a draft with cleared DriveFileID
	survivingDraft, err := db.GetDocument(editedDoc.ID)
	if err != nil || survivingDraft == nil {
		t.Fatalf("expected EditedLocally draft to survive pruning, err=%v", err)
	}
	if survivingDraft.DriveFileID != "" || survivingDraft.Status != "draft" || survivingDraft.Content != "My precious local draft edits" {
		t.Errorf("unexpected surviving draft state: %+v", survivingDraft)
	}
	// FolderWithDraft and its unpublished child draft must survive!
	survivingFolder, err := db.GetDocument(folderWithDraft.ID)
	if err != nil || survivingFolder == nil || survivingFolder.DriveFileID != "" {
		t.Errorf("expected FolderWithDraft to survive detached, got %+v err=%v", survivingFolder, err)
	}
	if child, err := db.GetDocument(childDraft.ID); err != nil || child == nil {
		t.Errorf("expected Unpublished Child draft to survive, err=%v", err)
	}

	// 4. Transient Drive ListFiles error must NOT prune existing published docs
	mock.listErr = map[string]error{"drive-root": fmt.Errorf("network timeout")}
	if _, err := sm.SyncWorkspace(ws); err == nil {
		t.Fatal("expected error on ListFiles failure")
	}
	keepDoc, err := db.GetDocumentByDriveFileID(ws.ID, "f-keep")
	if err != nil || keepDoc == nil || keepDoc.Content != "Keep v2 from teammate" {
		t.Errorf("Keep.md should remain intact after failed sync, got %+v err=%v", keepDoc, err)
	}
	_ = time.Now()
}

// A teammate deleting a published folder must report every page in it, not
// just the folder: open editors and the MCP sync_pull tool match on page IDs.
func TestSyncWorkspaceDeletedFolderReportsChildren(t *testing.T) {
	dir := t.TempDir()
	db, err := storage.NewDatabase(dir)
	if err != nil {
		t.Fatalf("NewDatabase: %v", err)
	}
	defer db.Close()

	ws, err := db.CreateWorkspace("Team Wiki", "drive-root")
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	t1 := "2026-12-01T10:00:00.000Z"
	mock := &mockDriveSyncClient{
		folders: map[string][]*googledrive.File{
			"drive-root": {
				{Id: "dir", Name: "Dir", MimeType: "application/vnd.google-apps.folder", ModifiedTime: t1},
			},
			"dir": {
				{Id: "child", Name: "Child.md", MimeType: "text/markdown", ModifiedTime: t1},
				{Id: "sub", Name: "Sub", MimeType: "application/vnd.google-apps.folder", ModifiedTime: t1},
			},
			"sub": {
				{Id: "grandchild", Name: "Grand.md", MimeType: "text/markdown", ModifiedTime: t1},
			},
		},
		contents: map[string]string{"child": "c", "grandchild": "g"},
	}
	sm := NewSyncManager(mock, db, dir)
	if _, err := sm.SyncWorkspace(ws); err != nil {
		t.Fatalf("initial SyncWorkspace: %v", err)
	}
	want := map[string]bool{}
	for _, fid := range []string{"dir", "child", "sub", "grandchild"} {
		d, _ := db.GetDocumentByDriveFileID(ws.ID, fid)
		if d == nil {
			t.Fatalf("expected %s to be pulled", fid)
		}
		want[d.ID] = true
	}

	mock.folders["drive-root"] = []*googledrive.File{}
	res, err := sm.SyncWorkspace(ws)
	if err != nil {
		t.Fatalf("second SyncWorkspace: %v", err)
	}
	if len(res.DeletedIDs) != len(want) {
		t.Fatalf("DeletedIDs = %v, want all %d pages of the subtree", res.DeletedIDs, len(want))
	}
	for _, id := range res.DeletedIDs {
		if !want[id] {
			t.Errorf("unexpected deleted ID %s", id)
		}
		if d, _ := db.GetDocument(id); d != nil {
			t.Errorf("page %s still in DB", id)
		}
	}
}
