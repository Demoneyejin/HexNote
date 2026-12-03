package models

import (
	"encoding/json"
	"fmt"
	"time"
)

type Document struct {
	ID              string     `json:"id"`
	Title           string     `json:"title"`
	Content         string     `json:"content"`
	ParentID        string     `json:"parentId"`
	WorkspaceID     string     `json:"workspaceId,omitempty"`
	DriveFileID     string     `json:"driveFileId,omitempty"`
	SortOrder       int        `json:"sortOrder"`
	IsFolder        bool       `json:"isFolder"`
	IsDirty         bool       `json:"isDirty"`
	Status          string     `json:"status"` // "draft" or "published"
	CreatedAt       time.Time  `json:"createdAt"`
	UpdatedAt       time.Time  `json:"updatedAt"`
	DriveModifiedAt *time.Time `json:"driveModifiedAt,omitempty"`
}

// DocumentWithHash embeds Document with its SHA-256 content hash, extracted ue:// links,
// and optional UE link validation results (when validated against a live UE instance).
type DocumentWithHash struct {
	Document
	ContentHash    string             `json:"contentHash"`
	UELinks        []string           `json:"ueLinks"`
	LinkValidation []UELinkValidation `json:"linkValidation,omitempty"`
}

// UERef represents a single extracted ue:// reference stored in document_ue_refs.
type UERef struct {
	DocumentID  string `json:"documentId"`
	WorkspaceID string `json:"workspaceId"`
	RefType     string `json:"refType"`
	TargetPath  string `json:"targetPath"`
	TargetGUID  string `json:"targetGuid,omitempty"`
	RawURI      string `json:"rawUri"`
}

// BacklinkResult represents a HexNote document that links to a UE target.
type BacklinkResult struct {
	DocumentID  string `json:"documentId"`
	Title       string `json:"title"`
	DriveFileID string `json:"driveFileId,omitempty"`
	RefType     string `json:"refType"`
	RawURI      string `json:"rawUri"`
}

// UELinkValidation is the per-URI validation result returned by Unreal Engine /ue/validate-links.
type UELinkValidation struct {
	URI         string `json:"uri"`
	Valid       bool   `json:"valid"`
	RedirectURI string `json:"redirectUri,omitempty"`
	Suggestion  string `json:"suggestion,omitempty"`
	Reason      string `json:"reason,omitempty"`
}

// PublishConflictError is returned by PublishDocument when Google Drive has a newer
// version than the document's last synced DriveModifiedAt.
type PublishConflictError struct {
	DocumentID        string    `json:"documentId"`
	RemoteModifiedAt  time.Time `json:"remoteModifiedAt"`
	LastModifyingUser string    `json:"lastModifyingUser,omitempty"`
	RemoteContent     string    `json:"remoteContent"`
}

func (e *PublishConflictError) HumanMessage() string {
	who := e.LastModifyingUser
	if who == "" {
		who = "another user"
	}
	return fmt.Sprintf("publish conflict: document was modified on Drive by %s at %s", who, e.RemoteModifiedAt.Format(time.RFC3339))
}

func (e *PublishConflictError) Error() string {
	if b, err := json.Marshal(e); err == nil {
		return "PUBLISH_CONFLICT:" + string(b)
	}
	return e.HumanMessage()
}

// HashConflictError is returned when an optimistic-locking write receives a stale expectedHash.
type HashConflictError struct {
	DocumentID   string `json:"documentId"`
	ExpectedHash string `json:"expectedHash"`
	CurrentHash  string `json:"currentHash"`
}

func (e *HashConflictError) HumanMessage() string {
	return fmt.Sprintf("content hash mismatch for document %s: expected %s, current %s", e.DocumentID, e.ExpectedHash, e.CurrentHash)
}

func (e *HashConflictError) Error() string {
	if b, err := json.Marshal(e); err == nil {
		return "HASH_CONFLICT:" + string(b)
	}
	return e.HumanMessage()
}

type TreeNode struct {
	Document Document    `json:"document"`
	Children []*TreeNode `json:"children"`
}

type SearchResult struct {
	ID      string `json:"id"`
	Title   string `json:"title"`
	Snippet string `json:"snippet"`
}

// RestoreResult is what RestoreVersion did. BackupID/BackupTitle name the
// page that holds the text from before the restore, when one was needed.
type RestoreResult struct {
	Document    *Document `json:"document"`
	BackupID    string    `json:"backupId,omitempty"`
	BackupTitle string    `json:"backupTitle,omitempty"`
}

type Revision struct {
	RevisionID        string `json:"revisionId"`
	ModifiedTime      string `json:"modifiedTime"`
	Size              int64  `json:"size"`
	LastModifyingUser string `json:"lastModifyingUser,omitempty"`
}
