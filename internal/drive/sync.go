package drive

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"hexnote/internal/models"
	"hexnote/internal/storage"

	googledrive "google.golang.org/api/drive/v3"
)

// DriveSyncClient is the minimal Google Drive API surface required by SyncManager.
// *Client implements this interface; unit tests can substitute an in-memory mock.
type DriveSyncClient interface {
	ListFiles(folderID string) ([]*googledrive.File, error)
	DownloadFile(fileID string) (string, error)
	DownloadBinaryData(fileID string) ([]byte, error)
	// GetFileInfo verifies the workspace folder is still readable before
	// missing files are treated as remote deletions.
	GetFileInfo(fileID string) (*FileInfo, error)
	// TrashFile retries Drive trash calls recorded as tombstones.
	TrashFile(fileID string) error
}

// SyncManager handles pulling published content from Google Drive.
// Push (publishing) is handled explicitly via PublishDocument in app.go.
type SyncManager struct {
	client     DriveSyncClient
	db         *storage.Database
	appDataDir string

	statusMu sync.RWMutex
	status   models.SyncStatus

	// mu prevents concurrent syncs from colliding
	mu sync.Mutex
}

// ParseTime parses a Google Drive timestamp.
func ParseTime(s string) (time.Time, error) { return parseDriveTime(s) }

// parseDriveTime parses a Google Drive timestamp which may or may not have
// fractional seconds. Go's time.RFC3339 rejects fractional seconds and
// time.RFC3339Nano requires them, so we try both.
func parseDriveTime(s string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		t, err = time.Parse(time.RFC3339, s)
	}
	return t, err
}

func NewSyncManager(client DriveSyncClient, db *storage.Database, appDataDir string) *SyncManager {
	return &SyncManager{
		client:     client,
		db:         db,
		appDataDir: appDataDir,
		status:     models.SyncStatus{State: "idle"},
	}
}

func (sm *SyncManager) setStatus(s models.SyncStatus) {
	sm.statusMu.Lock()
	sm.status = s
	sm.statusMu.Unlock()
}

func (sm *SyncManager) GetStatus() models.SyncStatus {
	sm.statusMu.RLock()
	defer sm.statusMu.RUnlock()
	return sm.status
}

// SyncWorkspace retries pending Drive trash operations, pulls published content
// from Drive into the local DB, and prunes documents that were deleted remotely
// on Drive (keeping anything with unpublished local work as a detached draft).
func (sm *SyncManager) SyncWorkspace(workspace *models.Workspace) (*models.SyncResult, error) {
	sm.mu.Lock()
	defer sm.mu.Unlock()

	sm.setStatus(models.SyncStatus{State: "syncing", Message: "Refreshing..."})

	sm.retryPendingTrash(workspace)

	res, err := sm.pullFromDrive(workspace)
	if err != nil {
		sm.setStatus(models.SyncStatus{State: "error", Message: fmt.Sprintf("Refresh failed: %v", err)})
		return nil, err
	}

	sm.db.UpdateWorkspaceSyncTime(workspace.ID)
	now := time.Now().UTC()
	sm.setStatus(models.SyncStatus{State: "idle", Message: "Up to date", LastSynced: &now})

	return res, nil
}

// CheckRemoteUpdates performs a read-only check of Google Drive against the local
// workspace tree without downloading file contents or mutating SQLite.
func (sm *SyncManager) CheckRemoteUpdates(workspace *models.Workspace) (*models.RemoteUpdateSummary, error) {
	tree, err := sm.db.GetDocumentTree(workspace.ID)
	if err != nil {
		return nil, err
	}
	localByDriveID := make(map[string]*models.Document)
	flattenTree(tree, localByDriveID)

	// Pages deleted on this PC whose Drive trash is still pending are not
	// "new from a teammate" (pullFolder skips them the same way).
	skip := make(map[string]bool)
	if tombstones, err := sm.db.GetDeletedDriveFiles(workspace.ID); err == nil {
		for _, id := range tombstones {
			skip[id] = true
		}
	}

	titles := make([]string, 0)
	if err := sm.checkFolderUpdates(workspace.DriveFolderID, localByDriveID, skip, &titles); err != nil {
		return nil, err
	}

	// Remaining local published non-folder docs were deleted remotely on Drive
	for _, doc := range localByDriveID {
		if !doc.IsFolder && doc.Status == "published" {
			titles = append(titles, doc.Title)
		}
	}

	return &models.RemoteUpdateSummary{
		Count:  len(titles),
		Titles: titles,
	}, nil
}

func (sm *SyncManager) checkFolderUpdates(driveFolderID string, localByDriveID map[string]*models.Document, skip map[string]bool, titles *[]string) error {
	files, err := sm.client.ListFiles(driveFolderID)
	if err != nil {
		return err
	}

	for _, f := range files {
		if skip[f.Id] {
			continue
		}
		isFolder := f.MimeType == "application/vnd.google-apps.folder"
		isMd := strings.HasSuffix(strings.ToLower(f.Name), ".md")

		localDoc, exists := localByDriveID[f.Id]
		if !exists {
			if isMd {
				*titles = append(*titles, strings.TrimSuffix(f.Name, ".md"))
			}
			if isFolder {
				if err := sm.checkFolderUpdates(f.Id, localByDriveID, skip, titles); err != nil {
					return err
				}
			}
			continue
		}

		if isMd && f.ModifiedTime != "" {
			remoteTime, parseErr := parseDriveTime(f.ModifiedTime)
			if parseErr == nil {
				if localDoc.DriveModifiedAt == nil || RemoteIsNewer(remoteTime, *localDoc.DriveModifiedAt) {
					*titles = append(*titles, strings.TrimSuffix(f.Name, ".md"))
				}
			}
		}

		if isFolder {
			if err := sm.checkFolderUpdates(f.Id, localByDriveID, skip, titles); err != nil {
				return err
			}
		}
		delete(localByDriveID, f.Id)
	}

	return nil
}

// retryPendingTrash trashes Drive files of pages that were deleted while the
// trash call could not be made (offline, signed out). A file that no longer
// exists counts as done. Other failures keep the tombstone for next time.
func (sm *SyncManager) retryPendingTrash(workspace *models.Workspace) {
	ids, err := sm.db.GetDeletedDriveFiles(workspace.ID)
	if err != nil {
		return
	}
	for _, id := range ids {
		err := sm.client.TrashFile(id)
		if err == nil || IsNotFound(err) {
			sm.db.RemoveDeletedDriveFile(workspace.ID, id)
		}
	}
}

// pullRun holds the state of one pull pass.
type pullRun struct {
	workspace *models.Workspace
	// local maps Drive file IDs to local documents; entries are removed as
	// the corresponding Drive files are seen, so what remains was not found.
	local map[string]*models.Document
	// skip holds Drive IDs of pages the user deleted locally (tombstones).
	skip   map[string]bool
	result *models.SyncResult
}

// pullFromDrive downloads published files from Drive into local DB (recursive),
// then prunes local records whose Drive counterparts no longer exist.
func (sm *SyncManager) pullFromDrive(workspace *models.Workspace) (*models.SyncResult, error) {
	tree, err := sm.db.GetDocumentTree(workspace.ID)
	if err != nil {
		return nil, err
	}
	run := &pullRun{
		workspace: workspace,
		local:     make(map[string]*models.Document),
		skip:      make(map[string]bool),
		result: &models.SyncResult{
			UpdatedIDs:  make([]string, 0),
			DeletedIDs:  make([]string, 0),
			DetachedIDs: make([]string, 0),
		},
	}
	flattenTree(tree, run.local)
	tombstones, err := sm.db.GetDeletedDriveFiles(workspace.ID)
	if err != nil {
		return nil, err
	}
	for _, id := range tombstones {
		run.skip[id] = true
	}

	if err := sm.pullFolder(run, workspace.DriveFolderID, ""); err != nil {
		return nil, err
	}

	// An empty listing does not prove anything was deleted: Drive also
	// returns nothing for a folder this sign-in cannot see (access removed,
	// a different Google account, a folder in the trash). Only when the
	// workspace folder itself is readable and not trashed do missing files
	// mean a teammate deleted them.
	root, err := sm.client.GetFileInfo(workspace.DriveFolderID)
	if err != nil {
		return nil, fmt.Errorf("check the workspace folder: %w", err)
	}
	if root.Trashed {
		return nil, fmt.Errorf("ERR_NOTFOUND: the workspace folder %q is in the Google Drive trash", root.Name)
	}

	// Every folder was listed successfully, so anything left in run.local is
	// no longer in the workspace on Drive: a teammate trashed or deleted it.
	sm.reconcileMissing(tree, run)
	return run.result, nil
}

// reconcileMissing handles local documents whose Drive file was not found.
// A subtree with no local-only work is deleted locally. A subtree that holds
// unpublished edits is kept: its missing Drive links are cleared and the
// pages become drafts, so publishing creates new files instead of writing
// into a trashed one.
func (sm *SyncManager) reconcileMissing(tree []*models.TreeNode, run *pullRun) {
	if len(run.local) == 0 {
		return
	}
	var walk func(nodes []*models.TreeNode, parentMissing bool)
	walk = func(nodes []*models.TreeNode, parentMissing bool) {
		for _, node := range nodes {
			doc := node.Document
			_, missing := run.local[doc.DriveFileID]
			missing = missing && doc.DriveFileID != ""
			if missing && !parentMissing {
				if subtreeHasLocalWork(node) {
					detachMissing(sm, node, run)
				} else {
					// DeleteDocument removes the whole subtree, so report
					// every page in it: open editors, the MCP sync_pull
					// tool and the "N pages deleted" count all match on
					// individual page IDs, not just the top folder.
					if err := sm.db.DeleteDocument(doc.ID); err == nil {
						run.result.DeletedIDs = appendSubtreeIDs(run.result.DeletedIDs, node)
					}
				}
				continue
			}
			walk(node.Children, parentMissing || missing)
		}
	}
	walk(tree, false)
}

// RemoteIsNewer reports whether Drive's modifiedTime is later than the version
// this PC last synced. It is the one comparison used by pull, the remote-update
// check and the publish conflict check, so they never disagree about whether a
// teammate's version is newer. It compares at millisecond precision because
// SQLite round-trips DriveModifiedAt at that precision. There is deliberately
// no clock-skew allowance: every write path stores Drive's own modifiedTime,
// and a skew window would let Publish overwrite a teammate's version saved
// inside it. A legacy value taken from this PC's clock can at worst cause one
// extra conflict prompt (or one redundant re-download), never lost work.
func RemoteIsNewer(remote, local time.Time) bool {
	return remote.Truncate(time.Millisecond).After(local.Truncate(time.Millisecond))
}

// appendSubtreeIDs appends the local IDs of node and all its descendants.
func appendSubtreeIDs(ids []string, node *models.TreeNode) []string {
	ids = append(ids, node.Document.ID)
	for _, c := range node.Children {
		ids = appendSubtreeIDs(ids, c)
	}
	return ids
}

// subtreeHasLocalWork reports whether a node or any descendant has content
// that exists only on this PC: a draft page (unpublished edits), or a draft
// folder (created locally, or renamed/moved here without reaching Drive yet).
func subtreeHasLocalWork(node *models.TreeNode) bool {
	if node.Document.Status != "published" {
		return true
	}
	for _, c := range node.Children {
		if subtreeHasLocalWork(c) {
			return true
		}
	}
	return false
}

func detachMissing(sm *SyncManager, node *models.TreeNode, run *pullRun) {
	doc := node.Document
	if _, missing := run.local[doc.DriveFileID]; missing && doc.DriveFileID != "" {
		// ClearDriveFileID also forgets drive_modified_at: the next publish
		// creates a new Drive file instead of comparing against a dead one.
		sm.db.ClearDriveFileID(doc.ID)
		sm.db.SetDocumentStatus(doc.ID, "draft")
		run.result.DetachedIDs = append(run.result.DetachedIDs, doc.ID)
	}
	for _, c := range node.Children {
		detachMissing(sm, c, run)
	}
}

// pullFolder syncs a single Drive folder into the local DB, then recurses into
// subfolders. Any listing error aborts the pull so that files in an unlisted
// folder are never mistaken for deleted ones.
func (sm *SyncManager) pullFolder(run *pullRun, driveFolderID string, localParentID string) error {
	workspace := run.workspace
	files, err := sm.client.ListFiles(driveFolderID)
	if err != nil {
		return err
	}

	for _, f := range files {
		// A page deleted on this PC whose Drive file could not be trashed yet.
		if run.skip[f.Id] {
			continue
		}

		isFolder := f.MimeType == "application/vnd.google-apps.folder"
		isMd := strings.HasSuffix(strings.ToLower(f.Name), ".md")

		localDoc, exists := run.local[f.Id]

		if !exists {
			// New item from Drive — create locally as published
			title := f.Name
			content := ""

			if isMd {
				title = strings.TrimSuffix(f.Name, ".md")
				downloaded, dlErr := sm.client.DownloadFile(f.Id)
				if dlErr != nil {
					continue
				}
				content = RewriteImagePaths(downloaded, workspace.ID)
			}

			doc, err := sm.db.CreateDocument(title, localParentID, workspace.ID, isFolder)
			if err != nil {
				continue
			}

			if isMd || (!isFolder && !isMd) {
				sm.db.UpdateDocumentFromSync(doc.ID, title, content)
			}
			sm.db.SetDriveFileID(doc.ID, f.Id)
			sm.db.SetDocumentStatus(doc.ID, "published")
			if f.ModifiedTime != "" {
				if t, err := parseDriveTime(f.ModifiedTime); err == nil {
					sm.db.SetDriveModifiedAt(doc.ID, t)
				}
			}
			sm.db.ClearDirty(doc.ID)

			// Download binary files (images etc.) to local cache
			if !isFolder && !isMd {
				sm.downloadToImageCache(workspace.ID, f.Name, f.Id)
			}

			run.result.UpdatedIDs = append(run.result.UpdatedIDs, doc.ID)

			if isFolder {
				if err := sm.pullFolder(run, f.Id, doc.ID); err != nil {
					return err
				}
			}

		} else {
			// Seen on Drive: not a remote deletion.
			delete(run.local, f.Id)

			// Existing item — only update if it's still published locally.
			// If the user has made local edits (status = 'draft'), don't
			// overwrite their work — they'll publish when ready.
			if isMd && f.ModifiedTime != "" && localDoc.Status == "published" {
				remoteTime, parseErr := parseDriveTime(f.ModifiedTime)
				isNewer := parseErr == nil && (localDoc.DriveModifiedAt == nil || RemoteIsNewer(remoteTime, *localDoc.DriveModifiedAt))
				if isNewer {
					content, err := sm.client.DownloadFile(f.Id)
					if err == nil {
						title := strings.TrimSuffix(f.Name, ".md")
						content = RewriteImagePaths(content, workspace.ID)
						// The tree was read when the refresh started; the user
						// may have saved an edit since. Only a page that is
						// still published takes the Drive version.
						if ok, _ := sm.db.UpdatePublishedFromSync(localDoc.ID, title, content, remoteTime); ok {
							run.result.UpdatedIDs = append(run.result.UpdatedIDs, localDoc.ID)
						}
					}
				}
			}

			// Re-download binary files if missing locally
			if !isFolder && !isMd {
				sm.downloadToImageCacheIfMissing(workspace.ID, f.Name, f.Id)
			}

			// A teammate moved it to another folder. A local move that has
			// not reached Drive yet (status draft) wins until it is published.
			if localDoc.ParentID != localParentID && localDoc.Status == "published" {
				sm.db.SetParentFromSync(localDoc.ID, localParentID)
				localDoc.ParentID = localParentID
				run.result.UpdatedIDs = append(run.result.UpdatedIDs, localDoc.ID)
			}

			// A teammate renamed the folder. A local rename that has not
			// reached Drive yet (status draft) wins until it is published.
			if isFolder && f.Name != localDoc.Title && localDoc.Status == "published" {
				sm.db.UpdateDocumentFromSync(localDoc.ID, f.Name, "")
				run.result.UpdatedIDs = append(run.result.UpdatedIDs, localDoc.ID)
			}

			if isFolder {
				if err := sm.pullFolder(run, f.Id, localDoc.ID); err != nil {
					return err
				}
			}
		}
	}

	return nil
}

// RewriteImagePaths points every image link form found in markdown from Drive
// (old absolute /images/<uuid>/, double slash, new relative assets/) at this
// PC's image cache. See images.go.
func RewriteImagePaths(content, localWorkspaceID string) string {
	return LocalizeContent(content, localWorkspaceID)
}

// downloadToImageCache downloads a binary file from Drive and saves it to the local image cache.
func (sm *SyncManager) downloadToImageCache(workspaceID, filename, driveFileID string) {
	data, err := sm.client.DownloadBinaryData(driveFileID)
	if err != nil {
		return
	}

	cacheDir := filepath.Join(sm.appDataDir, "image_cache", workspaceID)
	os.MkdirAll(cacheDir, 0700)

	safeFilename := filepath.Base(filename)
	localPath := filepath.Join(cacheDir, safeFilename)

	absPath, _ := filepath.Abs(localPath)
	absCacheDir, _ := filepath.Abs(cacheDir)
	if !strings.HasPrefix(absPath, absCacheDir) {
		return
	}

	os.WriteFile(localPath, data, 0644)

	existing, _ := sm.db.GetImageAsset(workspaceID, safeFilename)
	if existing == nil {
		asset, err := sm.db.CreateImageAsset(workspaceID, safeFilename)
		if err == nil && asset != nil {
			sm.db.SetImageDriveFileID(asset.ID, driveFileID)
		}
	}
}

// downloadToImageCacheIfMissing only downloads if the file doesn't already exist locally.
func (sm *SyncManager) downloadToImageCacheIfMissing(workspaceID, filename, driveFileID string) {
	safeFilename := filepath.Base(filename)
	cacheDir := filepath.Join(sm.appDataDir, "image_cache", workspaceID)
	localPath := filepath.Join(cacheDir, safeFilename)

	if _, err := os.Stat(localPath); err == nil {
		return
	}
	sm.downloadToImageCache(workspaceID, filename, driveFileID)
}

// flattenTree extracts all documents from a tree into a map keyed by DriveFileID
func flattenTree(nodes []*models.TreeNode, m map[string]*models.Document) {
	for _, node := range nodes {
		if node.Document.DriveFileID != "" {
			doc := node.Document // copy
			m[doc.DriveFileID] = &doc
		}
		if node.Children != nil {
			flattenTree(node.Children, m)
		}
	}
}
