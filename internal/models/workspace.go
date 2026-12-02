package models

import "time"

type Label struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Color string `json:"color"`
}

type Settings struct {
	SyncIntervalSecs  int    `json:"syncIntervalSecs"`
	Theme             string `json:"theme"`
	AutoSaveDelaySecs int    `json:"autoSaveDelaySecs"`
}

func DefaultSettings() Settings {
	return Settings{
		SyncIntervalSecs:  60,
		Theme:             "system",
		AutoSaveDelaySecs: 2,
	}
}

// Workspace represents a Google Drive folder used as a knowledge base root
type Workspace struct {
	ID             string     `json:"id"`
	Name           string     `json:"name"`
	DriveFolderID  string     `json:"driveFolderId"`
	DriveFolderURL string     `json:"driveFolderUrl"`
	LastSyncedAt   *time.Time `json:"lastSyncedAt,omitempty"`
	CreatedAt      time.Time  `json:"createdAt"`
	IsActive       bool       `json:"isActive"`
}

// WorkspaceMember represents a collaborator with Drive permissions
type WorkspaceMember struct {
	ID           string `json:"id"`
	WorkspaceID  string `json:"workspaceId"`
	Email        string `json:"email"`
	Role         string `json:"role"` // "reader", "writer", "owner"
	DisplayName  string `json:"displayName"`
	PermissionID string `json:"permissionId"`
}

// DriveFolder is a lightweight representation for the folder picker
type DriveFolder struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	ParentID string `json:"parentId,omitempty"`
}

// AuthStatus represents the current authentication state
type AuthStatus struct {
	HasCredentials bool   `json:"hasCredentials"`
	IsSignedIn     bool   `json:"isSignedIn"`
	UserEmail      string `json:"userEmail,omitempty"`
}

// SyncStatus represents the current sync state
type SyncStatus struct {
	State      string     `json:"state"` // "idle", "syncing", "error"
	Message    string     `json:"message"`
	LastSynced *time.Time `json:"lastSynced,omitempty"`
}

// FileMetadata holds Drive file metadata used for pre-publish conflict detection.
type FileMetadata struct {
	ID                string    `json:"id"`
	Name              string    `json:"name"`
	ModifiedTime      time.Time `json:"modifiedTime"`
	LastModifyingUser string    `json:"lastModifyingUser,omitempty"`
}

// SyncResult describes changes applied during SyncWorkspace.
type SyncResult struct {
	UpdatedIDs  []string `json:"updatedIds"`
	DeletedIDs  []string `json:"deletedIds"`
	DetachedIDs []string `json:"detachedIds"`
}

// RemoteUpdateSummary describes remote changes detected without mutating local DB.
type RemoteUpdateSummary struct {
	Count  int      `json:"count"`
	Titles []string `json:"titles"`
}

// ServerInfo describes the running local HexNote HTTP+WS daemon (stored in server.json).
type ServerInfo struct {
	Port    int    `json:"port"`
	Token   string `json:"token"`
	PID     int    `json:"pid"`
	Version string `json:"version"`
}

// UEInstance describes a live Unreal Engine Editor instance (stored in ue_instances/<hash>.json).
type UEInstance struct {
	ProjectName            string `json:"projectName"`
	UProjectPath           string `json:"uprojectPath"`
	Port                   int    `json:"port"`
	Token                  string `json:"token,omitempty"`
	PID                    int    `json:"pid"`
	EngineVersion          string `json:"engineVersion,omitempty"`
	WorkspaceDriveFolderID string `json:"workspaceDriveFolderId,omitempty"`
}
