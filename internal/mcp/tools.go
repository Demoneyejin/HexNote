package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// DocumentPayload captures HexNote's Document / DocumentWithHash JSON shape.
// Unknown extra fields are preserved cleanly in raw responses when needed.
type DocumentPayload struct {
	ID              string               `json:"id"`
	Title           string               `json:"title"`
	Content         string               `json:"content"`
	ParentID        string               `json:"parentId"`
	WorkspaceID     string               `json:"workspaceId,omitempty"`
	DriveFileID     string               `json:"driveFileId,omitempty"`
	SortOrder       int                  `json:"sortOrder,omitempty"`
	IsFolder        bool                 `json:"isFolder"`
	IsDirty         bool                 `json:"isDirty,omitempty"`
	Status          string               `json:"status"`
	CreatedAt       string               `json:"createdAt,omitempty"`
	UpdatedAt       string               `json:"updatedAt,omitempty"`
	DriveModifiedAt string               `json:"driveModifiedAt,omitempty"`
	ContentHash     string               `json:"contentHash,omitempty"`
	UELinks         []string             `json:"ueLinks,omitempty"`
	LinkValidation  []LinkValidationItem `json:"linkValidation,omitempty"`
}

// WorkspacePayload captures HexNote's Workspace JSON shape.
type WorkspacePayload struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	DriveFolderID  string `json:"driveFolderId"`
	DriveFolderURL string `json:"driveFolderUrl,omitempty"`
	LastSyncedAt   string `json:"lastSyncedAt,omitempty"`
	CreatedAt      string `json:"createdAt,omitempty"`
	IsActive       bool   `json:"isActive"`
}

func (s *Server) registerAllTools() {
	// === Workspace & Sync ===
	s.registerTool(ToolDefinition{
		Name:        "hexnote_list_workspaces",
		Description: "List all configured HexNote workspaces and identify the currently active workspace.",
		InputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{},
		},
	}, s.toolListWorkspaces)

	s.registerTool(ToolDefinition{
		Name:        "hexnote_switch_workspace",
		Description: "Switch the active HexNote workspace by local workspaceId or shared Google Drive driveFolderId.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"workspaceId": map[string]any{
					"type":        "string",
					"description": "Local HexNote workspace ID.",
				},
				"driveFolderId": map[string]any{
					"type":        "string",
					"description": "Shared Google Drive folder ID bound to a workspace (e.g. from UE DefaultHexNote.ini).",
				},
			},
		},
	}, s.toolSwitchWorkspace)

	s.registerTool(ToolDefinition{
		Name:        "hexnote_sync_pull",
		Description: "Pull the latest published documents and deletions from Google Drive for the active workspace without overwriting local drafts.",
		InputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{},
		},
	}, s.toolSyncPull)

	// === Reading & Discovery ===
	s.registerTool(ToolDefinition{
		Name:        "hexnote_get_tree",
		Description: "Return the full folder and document hierarchy tree for the active HexNote workspace.",
		InputSchema: map[string]any{
			"type":       "object",
			"properties": map[string]any{},
		},
	}, s.toolGetTree)

	s.registerTool(ToolDefinition{
		Name:        "hexnote_search",
		Description: "Full-text search across document titles and content in the active HexNote workspace.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"query": map[string]any{
					"type":        "string",
					"description": "Search query string.",
				},
			},
			"required": []string{"query"},
		},
	}, s.toolSearch)

	s.registerTool(ToolDefinition{
		Name:        "hexnote_read_doc",
		Description: "Read a HexNote document by docId, relative workspace path, or Google Drive driveFileId. Returns title, Markdown content, contentHash (for optimistic locking), status, and extracted ue:// links.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"docId": map[string]any{
					"type":        "string",
					"description": "Local HexNote document ID.",
				},
				"path": map[string]any{
					"type":        "string",
					"description": "Portable relative document path in the workspace (e.g. 'Combat/DamageSystem').",
				},
				"driveFileId": map[string]any{
					"type":        "string",
					"description": "Portable Google Drive file ID.",
				},
			},
		},
	}, s.toolReadDoc)

	s.registerTool(ToolDefinition{
		Name:        "hexnote_get_backlinks",
		Description: "Find all HexNote wiki documents that reference a given Unreal Engine targetPath (e.g. '/Game/Characters/BP_Hero' or 'Source/MyGame/Hero.cpp') or Actor/Node targetGuid.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"targetPath": map[string]any{
					"type":        "string",
					"description": "Unreal asset, map, folder, or project-relative C++ source path.",
				},
				"targetGuid": map[string]any{
					"type":        "string",
					"description": "Optional Unreal Actor GUID or Blueprint Graph Node GUID.",
				},
			},
		},
	}, s.toolGetBacklinks)

	// === Safe AI Writing (Draft-First + Auto UE Link Validation) ===
	s.registerTool(ToolDefinition{
		Name:        "hexnote_create_doc",
		Description: "Create a new HexNote document or folder. Always saves as a Draft (never auto-publishes to Drive) and automatically validates any ue:// links against Unreal Editor when online.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"title": map[string]any{
					"type":        "string",
					"description": "Document or folder title.",
				},
				"parentId": map[string]any{
					"type":        "string",
					"description": "Optional parent folder document ID.",
				},
				"parentPath": map[string]any{
					"type":        "string",
					"description": "Optional parent folder path (e.g. 'Architecture/Combat') when parentId is not known.",
				},
				"content": map[string]any{
					"type":        "string",
					"description": "Initial Markdown content for the document.",
				},
				"isFolder": map[string]any{
					"type":        "boolean",
					"description": "Set true to create a folder instead of a document (default false).",
				},
				"projectName": map[string]any{
					"type":        "string",
					"description": "Optional Unreal project name to target when validating ue:// links.",
				},
			},
			"required": []string{"title"},
		},
	}, s.toolCreateDoc)

	s.registerTool(ToolDefinition{
		Name:        "hexnote_update_doc",
		Description: "Replace a HexNote document's content (and optionally title) using optimistic locking via expectedHash. Keeps the document in Draft status and validates any ue:// links against Unreal Editor when online.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"docId": map[string]any{
					"type":        "string",
					"description": "Target document ID.",
				},
				"title": map[string]any{
					"type":        "string",
					"description": "Optional updated title (preserves existing title if omitted).",
				},
				"content": map[string]any{
					"type":        "string",
					"description": "Complete updated Markdown content.",
				},
				"expectedHash": map[string]any{
					"type":        "string",
					"description": "SHA-256 contentHash from hexnote_read_doc to prevent clobbering concurrent edits.",
				},
				"projectName": map[string]any{
					"type":        "string",
					"description": "Optional Unreal project name for live ue:// link validation.",
				},
			},
			"required": []string{"docId", "content"},
		},
	}, s.toolUpdateDoc)

	s.registerTool(ToolDefinition{
		Name:        "hexnote_patch_section",
		Description: "Update or insert a single Markdown heading section while preserving Mermaid diagrams, images, and all other sections. Enforces expectedHash optimistic locking, keeps Draft status, and validates ue:// links.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"docId": map[string]any{
					"type":        "string",
					"description": "Target document ID.",
				},
				"heading": map[string]any{
					"type":        "string",
					"description": "Markdown heading text (with or without leading '#' markers) to update or append.",
				},
				"content": map[string]any{
					"type":        "string",
					"description": "New Markdown body for the section.",
				},
				"expectedHash": map[string]any{
					"type":        "string",
					"description": "SHA-256 contentHash from hexnote_read_doc for optimistic locking.",
				},
				"projectName": map[string]any{
					"type":        "string",
					"description": "Optional Unreal project name for live ue:// link validation.",
				},
			},
			"required": []string{"docId", "heading", "content"},
		},
	}, s.toolPatchSection)

	s.registerTool(ToolDefinition{
		Name:        "hexnote_append_doc",
		Description: "Safely append Markdown content to the end of a HexNote document. Enforces expectedHash optimistic locking, keeps Draft status, and validates ue:// links.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"docId": map[string]any{
					"type":        "string",
					"description": "Target document ID.",
				},
				"content": map[string]any{
					"type":        "string",
					"description": "Markdown content to append.",
				},
				"expectedHash": map[string]any{
					"type":        "string",
					"description": "SHA-256 contentHash from hexnote_read_doc for optimistic locking.",
				},
				"projectName": map[string]any{
					"type":        "string",
					"description": "Optional Unreal project name for live ue:// link validation.",
				},
			},
			"required": []string{"docId", "content"},
		},
	}, s.toolAppendDoc)

	s.registerTool(ToolDefinition{
		Name:        "hexnote_publish_doc",
		Description: "Explicitly publish a Draft HexNote document to Google Drive. Performs a pre-publish conflict check by default (force=false) so a teammate's newer Drive version is never silently overwritten.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"docId": map[string]any{
					"type":        "string",
					"description": "Document ID to publish.",
				},
				"force": map[string]any{
					"type":        "boolean",
					"description": "Set true ONLY after reviewing a publish conflict to intentionally overwrite Drive (default false).",
				},
			},
			"required": []string{"docId"},
		},
	}, s.toolPublishDoc)

	// === UE Grounding Tools ===
	s.registerTool(ToolDefinition{
		Name:        "ue_status",
		Description: "Return connected Unreal Editor instances, active project, current map, and selected assets/actors.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"projectName": map[string]any{
					"type":        "string",
					"description": "Optional Unreal project name if multiple Editor instances are running.",
				},
			},
		},
	}, s.toolUEStatus)

	s.registerTool(ToolDefinition{
		Name:        "ue_search_assets",
		Description: "Search the live Unreal Engine Asset Registry to obtain verified ue://asset/... URIs.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"query": map[string]any{
					"type":        "string",
					"description": "Asset name or path substring to search for.",
				},
				"class": map[string]any{
					"type":        "string",
					"description": "Optional Unreal class filter (e.g. 'Blueprint', 'StaticMesh', 'DataTable').",
				},
				"limit": map[string]any{
					"type":        "integer",
					"description": "Maximum number of results to return (default 25).",
				},
				"projectName": map[string]any{
					"type":        "string",
					"description": "Optional Unreal project name.",
				},
			},
			"required": []string{"query"},
		},
	}, s.toolUESearchAssets)

	s.registerTool(ToolDefinition{
		Name:        "ue_search_actors",
		Description: "Search actors in the active Unreal Engine level (including World Partition descriptors) to obtain verified ue://actor/...?guid=... URIs.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"query": map[string]any{
					"type":        "string",
					"description": "Actor label, name, or class substring to match.",
				},
				"level": map[string]any{
					"type":        "string",
					"description": "Optional level/map path filter.",
				},
				"limit": map[string]any{
					"type":        "integer",
					"description": "Maximum number of results to return (default 25).",
				},
				"projectName": map[string]any{
					"type":        "string",
					"description": "Optional Unreal project name.",
				},
			},
		},
	}, s.toolUESearchActors)

	s.registerTool(ToolDefinition{
		Name:        "ue_inspect_blueprint",
		Description: "Inspect a live Unreal Blueprint asset to obtain its graphs, functions, variables, and exact ue://bp-node/...?graph=...&node=... URIs with real NodeGuids.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"path": map[string]any{
					"type":        "string",
					"description": "Unreal asset path (e.g. '/Game/Characters/BP_Hero').",
				},
				"projectName": map[string]any{
					"type":        "string",
					"description": "Optional Unreal project name.",
				},
			},
			"required": []string{"path"},
		},
	}, s.toolUEInspectBlueprint)

	s.registerTool(ToolDefinition{
		Name:        "ue_find_cpp_symbol",
		Description: "Search Unreal project C++ source files and reflected UClass/UFunction symbols to obtain verified project-relative ue://cpp/Source/... URIs.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"query": map[string]any{
					"type":        "string",
					"description": "Free-text or filename search query.",
				},
				"symbol": map[string]any{
					"type":        "string",
					"description": "Exact or partial C++ class, function, or property symbol name.",
				},
				"limit": map[string]any{
					"type":        "integer",
					"description": "Maximum number of results to return (default 25).",
				},
				"projectName": map[string]any{
					"type":        "string",
					"description": "Optional Unreal project name.",
				},
			},
		},
	}, s.toolUEFindCppSymbol)

	s.registerTool(ToolDefinition{
		Name:        "ue_validate_links",
		Description: "Batch-validate an array of ue:// URIs against the live Unreal Editor (checking Asset Registry, redirectors, actors, Blueprint NodeGuids, and C++ paths).",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"uris": map[string]any{
					"type":        "array",
					"description": "List of ue:// URIs to validate.",
					"items": map[string]any{
						"type": "string",
					},
				},
				"projectName": map[string]any{
					"type":        "string",
					"description": "Optional Unreal project name.",
				},
			},
			"required": []string{"uris"},
		},
	}, s.toolUEValidateLinks)

	s.registerTool(ToolDefinition{
		Name:        "ue_capture_viewport",
		Description: "Capture the active Unreal Editor viewport as a PNG, upload it into HexNote, and return ready-to-embed Markdown with the image and a clickable ue://camera/... bookmark.",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"caption": map[string]any{
					"type":        "string",
					"description": "Optional alt-text / caption describing the viewport screenshot.",
				},
				"projectName": map[string]any{
					"type":        "string",
					"description": "Optional Unreal project name.",
				},
			},
		},
	}, s.toolUECaptureViewport)
}

// === Workspace & Sync Handlers ===

func (s *Server) toolListWorkspaces(ctx context.Context, _ json.RawMessage) (*ToolCallResult, error) {
	raw, err := s.client.RPC(ctx, "GetWorkspaces")
	if err != nil {
		return nil, err
	}
	var workspaces []WorkspacePayload
	if len(bytes.TrimSpace(raw)) > 0 && string(bytes.TrimSpace(raw)) != "null" {
		if err := json.Unmarshal(raw, &workspaces); err != nil {
			return nil, fmt.Errorf("decode workspaces: %w", err)
		}
	}
	if workspaces == nil {
		workspaces = []WorkspacePayload{}
	}

	var active *WorkspacePayload
	for i := range workspaces {
		if workspaces[i].IsActive {
			wsCopy := workspaces[i]
			active = &wsCopy
			break
		}
	}
	if active == nil {
		if activeRaw, activeErr := s.client.RPC(ctx, "GetActiveWorkspace"); activeErr == nil && len(bytes.TrimSpace(activeRaw)) > 0 && string(bytes.TrimSpace(activeRaw)) != "null" {
			var ws WorkspacePayload
			if json.Unmarshal(activeRaw, &ws) == nil && ws.ID != "" {
				active = &ws
			}
		}
	}

	return jsonToolResult(map[string]any{
		"workspaces":      workspaces,
		"activeWorkspace": active,
	})
}

func (s *Server) toolSwitchWorkspace(ctx context.Context, rawArgs json.RawMessage) (*ToolCallResult, error) {
	var args struct {
		WorkspaceID   string `json:"workspaceId"`
		DriveFolderID string `json:"driveFolderId"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}
	args.WorkspaceID = strings.TrimSpace(args.WorkspaceID)
	args.DriveFolderID = strings.TrimSpace(args.DriveFolderID)
	if args.WorkspaceID == "" && args.DriveFolderID == "" {
		return nil, errors.New("either workspaceId or driveFolderId is required")
	}

	targetID := args.WorkspaceID
	if targetID == "" {
		wsRaw, err := s.client.RPC(ctx, "GetWorkspaceByDriveFolderID", args.DriveFolderID)
		if err == nil && len(bytes.TrimSpace(wsRaw)) > 0 && string(bytes.TrimSpace(wsRaw)) != "null" {
			var ws WorkspacePayload
			if json.Unmarshal(wsRaw, &ws) == nil && ws.ID != "" {
				targetID = ws.ID
			}
		}
		if targetID == "" {
			// Fallback: scan GetWorkspaces if lookup returned null or isn't registered.
			listRaw, listErr := s.client.RPC(ctx, "GetWorkspaces")
			if listErr == nil {
				var list []WorkspacePayload
				if json.Unmarshal(listRaw, &list) == nil {
					for _, ws := range list {
						if ws.DriveFolderID == args.DriveFolderID {
							targetID = ws.ID
							break
						}
					}
				}
			}
		}
		if targetID == "" {
			return nil, fmt.Errorf("no local HexNote workspace found for driveFolderId %q", args.DriveFolderID)
		}
	}

	switchedRaw, err := s.client.RPC(ctx, "SwitchWorkspace", targetID)
	if err != nil {
		return nil, err
	}
	var switched any
	if len(bytes.TrimSpace(switchedRaw)) > 0 {
		_ = json.Unmarshal(switchedRaw, &switched)
	}
	return jsonToolResult(map[string]any{
		"workspace": switched,
	})
}

func (s *Server) toolSyncPull(ctx context.Context, _ json.RawMessage) (*ToolCallResult, error) {
	raw, err := s.client.RPC(ctx, "TriggerSync")
	if err != nil {
		return nil, err
	}
	var result struct {
		UpdatedIDs  []string `json:"updatedIds"`
		DeletedIDs  []string `json:"deletedIds"`
		DetachedIDs []string `json:"detachedIds"`
	}
	if len(bytes.TrimSpace(raw)) > 0 && string(bytes.TrimSpace(raw)) != "null" {
		_ = json.Unmarshal(raw, &result)
	}
	if result.UpdatedIDs == nil {
		result.UpdatedIDs = []string{}
	}
	if result.DeletedIDs == nil {
		result.DeletedIDs = []string{}
	}
	if result.DetachedIDs == nil {
		result.DetachedIDs = []string{}
	}
	return jsonToolResult(map[string]any{
		"synced":      true,
		"updatedIds":  result.UpdatedIDs,
		"deletedIds":  result.DeletedIDs,
		"detachedIds": result.DetachedIDs,
	})
}

// === Reading & Discovery Handlers ===

func (s *Server) toolGetTree(ctx context.Context, _ json.RawMessage) (*ToolCallResult, error) {
	raw, err := s.client.RPC(ctx, "GetDocumentTree")
	if err != nil {
		return nil, err
	}
	var tree any = []any{}
	if len(bytes.TrimSpace(raw)) > 0 && string(bytes.TrimSpace(raw)) != "null" {
		if err := json.Unmarshal(raw, &tree); err != nil {
			return nil, fmt.Errorf("decode document tree: %w", err)
		}
	}
	return jsonToolResult(map[string]any{
		"tree": tree,
	})
}

func (s *Server) toolSearch(ctx context.Context, rawArgs json.RawMessage) (*ToolCallResult, error) {
	var args struct {
		Query string `json:"query"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}
	if strings.TrimSpace(args.Query) == "" {
		return nil, errors.New("query is required")
	}
	raw, err := s.client.RPC(ctx, "SearchDocuments", args.Query)
	if err != nil {
		return nil, err
	}
	var results any = []any{}
	if len(bytes.TrimSpace(raw)) > 0 && string(bytes.TrimSpace(raw)) != "null" {
		if err := json.Unmarshal(raw, &results); err != nil {
			return nil, fmt.Errorf("decode search results: %w", err)
		}
	}
	return jsonToolResult(map[string]any{
		"query":   args.Query,
		"results": results,
	})
}

func (s *Server) toolReadDoc(ctx context.Context, rawArgs json.RawMessage) (*ToolCallResult, error) {
	var args struct {
		DocID       string `json:"docId"`
		Path        string `json:"path"`
		DriveFileID string `json:"driveFileId"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}
	args.DocID = strings.TrimSpace(args.DocID)
	args.Path = strings.TrimSpace(args.Path)
	args.DriveFileID = strings.TrimSpace(args.DriveFileID)

	if args.DocID == "" && args.Path == "" && args.DriveFileID == "" {
		return nil, errors.New("one of docId, path, or driveFileId is required")
	}

	var raw json.RawMessage
	var err error
	if args.DocID != "" {
		raw, err = s.client.RPC(ctx, "GetDocumentWithHash", args.DocID)
	} else {
		raw, err = s.client.RPC(ctx, "ResolveDocument", args.DriveFileID, args.Path)
	}
	if err != nil {
		return nil, err
	}

	doc, err := parseDocumentPayload(raw)
	if err != nil {
		return nil, err
	}
	ueLinks := ExtractUELinks(doc.Content)
	if len(ueLinks) == 0 && len(doc.UELinks) > 0 {
		ueLinks = doc.UELinks
	}

	return jsonToolResult(map[string]any{
		"doc":         doc,
		"id":          doc.ID,
		"title":       doc.Title,
		"content":     doc.Content,
		"contentHash": doc.ContentHash,
		"status":      doc.Status,
		"driveFileId": doc.DriveFileID,
		"parentId":    doc.ParentID,
		"isFolder":    doc.IsFolder,
		"ueLinks":     ueLinks,
	})
}

func (s *Server) toolGetBacklinks(ctx context.Context, rawArgs json.RawMessage) (*ToolCallResult, error) {
	var args struct {
		TargetPath string `json:"targetPath"`
		TargetGUID string `json:"targetGuid"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}
	args.TargetPath = strings.TrimSpace(args.TargetPath)
	args.TargetGUID = strings.TrimSpace(args.TargetGUID)
	if args.TargetPath == "" && args.TargetGUID == "" {
		return nil, errors.New("targetPath or targetGuid is required")
	}

	raw, err := s.client.GetBacklinks(ctx, args.TargetPath, args.TargetGUID)
	if err != nil {
		return nil, err
	}

	var backlinks any = []any{}
	var wrapped struct {
		Backlinks json.RawMessage `json:"backlinks"`
	}
	if json.Unmarshal(raw, &wrapped) == nil && len(bytes.TrimSpace(wrapped.Backlinks)) > 0 && string(bytes.TrimSpace(wrapped.Backlinks)) != "null" {
		_ = json.Unmarshal(wrapped.Backlinks, &backlinks)
	} else if len(bytes.TrimSpace(raw)) > 0 && string(bytes.TrimSpace(raw)) != "null" {
		_ = json.Unmarshal(raw, &backlinks)
	}

	return jsonToolResult(map[string]any{
		"targetPath": args.TargetPath,
		"targetGuid": args.TargetGUID,
		"backlinks":  backlinks,
	})
}

// === Safe AI Writing Handlers ===

func (s *Server) toolCreateDoc(ctx context.Context, rawArgs json.RawMessage) (*ToolCallResult, error) {
	var args struct {
		Title       string `json:"title"`
		ParentID    string `json:"parentId"`
		ParentPath  string `json:"parentPath"`
		Content     string `json:"content"`
		IsFolder    bool   `json:"isFolder"`
		ProjectName string `json:"projectName"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}
	args.Title = strings.TrimSpace(args.Title)
	if args.Title == "" {
		return nil, errors.New("title is required")
	}
	if args.IsFolder {
		args.Content = ""
	}

	raw, err := s.client.RPC(ctx, "CreateDocumentWithContent",
		args.Title,
		strings.TrimSpace(args.ParentID),
		strings.TrimSpace(args.ParentPath),
		args.Content,
		args.IsFolder,
		"ai",
	)
	if err != nil {
		return nil, err
	}

	doc, err := parseDocumentPayload(raw)
	if err != nil {
		return nil, err
	}
	if doc.Status == "" {
		doc.Status = "draft"
	}

	return s.buildWriteResult(ctx, doc, args.Content, args.ProjectName)
}

func (s *Server) toolUpdateDoc(ctx context.Context, rawArgs json.RawMessage) (*ToolCallResult, error) {
	var args struct {
		DocID        string `json:"docId"`
		Title        string `json:"title"`
		Content      string `json:"content"`
		ExpectedHash string `json:"expectedHash"`
		ProjectName  string `json:"projectName"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}
	args.DocID = strings.TrimSpace(args.DocID)
	if args.DocID == "" {
		return nil, errors.New("docId is required")
	}

	title := strings.TrimSpace(args.Title)
	if title == "" {
		existingRaw, err := s.client.RPC(ctx, "GetDocumentWithHash", args.DocID)
		if err != nil {
			return nil, fmt.Errorf("load existing document title: %w", err)
		}
		existing, err := parseDocumentPayload(existingRaw)
		if err != nil {
			return nil, err
		}
		title = existing.Title
	}

	raw, err := s.client.RPC(ctx, "UpdateDocumentExternal",
		args.DocID,
		title,
		args.Content,
		strings.TrimSpace(args.ExpectedHash),
		"ai",
	)
	if err != nil {
		var conflictErr *ConflictError
		if errors.As(err, &conflictErr) {
			return hashConflictToolResult(conflictErr), nil
		}
		return nil, err
	}

	doc, err := parseDocumentPayload(raw)
	if err != nil {
		return nil, err
	}
	return s.buildWriteResult(ctx, doc, args.Content, args.ProjectName)
}

func (s *Server) toolPatchSection(ctx context.Context, rawArgs json.RawMessage) (*ToolCallResult, error) {
	var args struct {
		DocID        string `json:"docId"`
		Heading      string `json:"heading"`
		Content      string `json:"content"`
		ExpectedHash string `json:"expectedHash"`
		ProjectName  string `json:"projectName"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}
	args.DocID = strings.TrimSpace(args.DocID)
	args.Heading = strings.TrimSpace(args.Heading)
	if args.DocID == "" {
		return nil, errors.New("docId is required")
	}
	if args.Heading == "" {
		return nil, errors.New("heading is required")
	}

	raw, err := s.client.RPC(ctx, "PatchSection",
		args.DocID,
		args.Heading,
		args.Content,
		strings.TrimSpace(args.ExpectedHash),
	)
	if err != nil {
		var conflictErr *ConflictError
		if errors.As(err, &conflictErr) {
			return hashConflictToolResult(conflictErr), nil
		}
		return nil, err
	}

	doc, err := parseDocumentPayload(raw)
	if err != nil {
		return nil, err
	}
	return s.buildWriteResult(ctx, doc, args.Content, args.ProjectName)
}

func (s *Server) toolAppendDoc(ctx context.Context, rawArgs json.RawMessage) (*ToolCallResult, error) {
	var args struct {
		DocID        string `json:"docId"`
		Content      string `json:"content"`
		ExpectedHash string `json:"expectedHash"`
		ProjectName  string `json:"projectName"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}
	args.DocID = strings.TrimSpace(args.DocID)
	if args.DocID == "" {
		return nil, errors.New("docId is required")
	}

	raw, err := s.client.RPC(ctx, "AppendToDocument",
		args.DocID,
		args.Content,
		strings.TrimSpace(args.ExpectedHash),
	)
	if err != nil {
		var conflictErr *ConflictError
		if errors.As(err, &conflictErr) {
			return hashConflictToolResult(conflictErr), nil
		}
		return nil, err
	}

	doc, err := parseDocumentPayload(raw)
	if err != nil {
		return nil, err
	}
	return s.buildWriteResult(ctx, doc, args.Content, args.ProjectName)
}

func (s *Server) toolPublishDoc(ctx context.Context, rawArgs json.RawMessage) (*ToolCallResult, error) {
	var args struct {
		DocID string `json:"docId"`
		Force bool   `json:"force"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}
	args.DocID = strings.TrimSpace(args.DocID)
	if args.DocID == "" {
		return nil, errors.New("docId is required")
	}

	method := "PublishDocument"
	if args.Force {
		method = "ForcePublishDocument"
	}

	raw, err := s.client.RPC(ctx, method, args.DocID)
	if err != nil {
		var conflictErr *ConflictError
		if errors.As(err, &conflictErr) {
			return publishConflictToolResult(args.DocID, conflictErr), nil
		}
		return nil, err
	}

	doc, err := parseDocumentPayload(raw)
	if err != nil {
		return nil, err
	}
	if doc.Status == "" {
		doc.Status = "published"
	}
	return jsonToolResult(map[string]any{
		"published": true,
		"doc":       doc,
		"status":    doc.Status,
	})
}

func (s *Server) buildWriteResult(ctx context.Context, doc *DocumentPayload, fallbackContent, projectName string) (*ToolCallResult, error) {
	contentToScan := doc.Content
	if contentToScan == "" {
		contentToScan = fallbackContent
	}
	ueLinks := ExtractUELinks(contentToScan)

	var summary LinkValidationSummary
	trimmedProject := strings.TrimSpace(projectName)
	if !doc.IsFolder && len(ueLinks) > 0 {
		if len(doc.LinkValidation) > 0 && trimmedProject == "" {
			summary = LinkValidationSummary{
				UEOnline: true,
				Results:  doc.LinkValidation,
				Warnings: buildValidationWarnings(doc.LinkValidation),
			}
		} else {
			summary = ValidateLinksBestEffort(ctx, s.client, ueLinks, trimmedProject)
			if summary.UEOnline {
				doc.LinkValidation = summary.Results
			}
		}
	} else {
		summary = LinkValidationSummary{
			UEOnline: false,
			Results:  []LinkValidationItem{},
		}
	}

	status := doc.Status
	if status == "" {
		status = "draft"
	}

	payload := map[string]any{
		"doc":            doc,
		"contentHash":    doc.ContentHash,
		"status":         status,
		"ueLinks":        ueLinks,
		"ueOnline":       summary.UEOnline,
		"linkValidation": summary.Results,
	}
	if len(summary.Warnings) > 0 {
		payload["warnings"] = summary.Warnings
	}
	if summary.OfflineMsg != "" {
		payload["note"] = summary.OfflineMsg
	}
	return jsonToolResult(payload)
}

func parseDocumentPayload(raw json.RawMessage) (*DocumentPayload, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return nil, errors.New("document not found")
	}

	// Support both flat DocumentWithHash (canonical #12) and nested {"document": {...}, "contentHash": "..."}.
	var flat DocumentPayload
	if err := json.Unmarshal(trimmed, &flat); err != nil {
		return nil, fmt.Errorf("decode document: %w", err)
	}
	if flat.ID == "" {
		var nested struct {
			Document       *DocumentPayload     `json:"document"`
			Doc            *DocumentPayload     `json:"doc"`
			ContentHash    string               `json:"contentHash"`
			UELinks        []string             `json:"ueLinks"`
			LinkValidation []LinkValidationItem `json:"linkValidation"`
		}
		if json.Unmarshal(trimmed, &nested) == nil {
			target := nested.Document
			if target == nil {
				target = nested.Doc
			}
			if target != nil {
				flat = *target
				if flat.ContentHash == "" {
					flat.ContentHash = nested.ContentHash
				}
				if len(flat.UELinks) == 0 {
					flat.UELinks = nested.UELinks
				}
				if len(flat.LinkValidation) == 0 {
					flat.LinkValidation = nested.LinkValidation
				}
			}
		}
	}

	if flat.ContentHash == "" {
		flat.ContentHash = ContentHash(flat.Content)
	}
	if flat.UELinks == nil {
		flat.UELinks = ExtractUELinks(flat.Content)
	}
	return &flat, nil
}

func hashConflictToolResult(conflictErr *ConflictError) *ToolCallResult {
	var parsed map[string]any
	_ = json.Unmarshal(conflictErr.Conflict, &parsed)

	resp := map[string]any{
		"error":        conflictErr.Error(),
		"conflict":     true,
		"conflictType": "hash_conflict",
		"guidance":     "The document changed since your last read. Call hexnote_read_doc to retrieve the latest content and contentHash before retrying.",
	}
	if parsed != nil {
		if v, ok := parsed["documentId"]; ok {
			resp["documentId"] = v
		}
		if v, ok := parsed["expectedHash"]; ok {
			resp["expectedHash"] = v
		}
		if v, ok := parsed["currentHash"]; ok {
			resp["currentHash"] = v
		}
		resp["details"] = parsed
	}
	b, _ := json.MarshalIndent(resp, "", "  ")
	return &ToolCallResult{
		Content: []ToolContent{{Type: "text", Text: string(b)}},
		IsError: true,
	}
}

func publishConflictToolResult(docID string, conflictErr *ConflictError) *ToolCallResult {
	var parsed map[string]any
	_ = json.Unmarshal(conflictErr.Conflict, &parsed)

	msg := conflictErr.Error()
	if msg == "" || msg == "conflict" {
		msg = "Publish blocked: Google Drive has a newer version of this document."
	}
	resp := map[string]any{
		"error":        msg,
		"conflict":     true,
		"conflictType": "publish_conflict",
		"documentId":   docID,
		"guidance":     "A teammate published a newer version to Google Drive. Review remoteContent or run hexnote_sync_pull to merge changes before calling hexnote_publish_doc with force=true.",
	}
	if parsed != nil {
		if v, ok := parsed["documentId"]; ok && v != "" {
			resp["documentId"] = v
		}
		if v, ok := parsed["remoteModifiedAt"]; ok {
			resp["remoteModifiedAt"] = v
		}
		if v, ok := parsed["lastModifyingUser"]; ok {
			resp["lastModifyingUser"] = v
		}
		if v, ok := parsed["remoteContent"]; ok {
			resp["remoteContent"] = v
		}
		resp["details"] = parsed
	}
	b, _ := json.MarshalIndent(resp, "", "  ")
	return &ToolCallResult{
		Content: []ToolContent{{Type: "text", Text: string(b)}},
		IsError: true,
	}
}

// === UE Grounding Tool Handlers ===

func (s *Server) toolUEStatus(ctx context.Context, rawArgs json.RawMessage) (*ToolCallResult, error) {
	var args struct {
		ProjectName string `json:"projectName"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}

	instances, err := s.client.GetUEInstances(ctx)
	if err != nil {
		return nil, err
	}
	if len(instances) == 0 {
		return jsonToolResult(map[string]any{
			"connected": false,
			"instances": []UEInstance{},
			"status":    nil,
			"message":   "No Unreal Editor instances are currently connected.",
		})
	}

	raw, statusCode, proxyErr := s.client.UEProxy(ctx, "GET", "/ue/status", nil, strings.TrimSpace(args.ProjectName))
	if proxyErr != nil || statusCode >= 400 {
		msg := ""
		if proxyErr != nil {
			msg = proxyErr.Error()
		} else {
			msg = fmt.Sprintf("HTTP %d: %s", statusCode, extractErrorText(raw))
		}
		return jsonToolResult(map[string]any{
			"connected": false,
			"instances": instances,
			"status":    nil,
			"message":   msg,
		})
	}

	var ueStatus any
	_ = json.Unmarshal(unwrapEnvelope(raw), &ueStatus)
	return jsonToolResult(map[string]any{
		"connected": true,
		"instances": instances,
		"status":    ueStatus,
	})
}

func (s *Server) toolUESearchAssets(ctx context.Context, rawArgs json.RawMessage) (*ToolCallResult, error) {
	var args struct {
		Query       string `json:"query"`
		Class       string `json:"class"`
		Limit       int    `json:"limit"`
		ProjectName string `json:"projectName"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}
	if strings.TrimSpace(args.Query) == "" {
		return nil, errors.New("query is required")
	}
	if args.Limit <= 0 {
		args.Limit = 25
	}

	q := url.Values{}
	q.Set("q", args.Query)
	if strings.TrimSpace(args.Class) != "" {
		q.Set("class", strings.TrimSpace(args.Class))
	}
	q.Set("limit", strconv.Itoa(args.Limit))

	return s.proxyGETAndReturnJSON(ctx, "/ue/search/assets?"+q.Encode(), args.ProjectName)
}

func (s *Server) toolUESearchActors(ctx context.Context, rawArgs json.RawMessage) (*ToolCallResult, error) {
	var args struct {
		Query       string `json:"query"`
		Level       string `json:"level"`
		Limit       int    `json:"limit"`
		ProjectName string `json:"projectName"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}
	if args.Limit <= 0 {
		args.Limit = 25
	}

	q := url.Values{}
	if strings.TrimSpace(args.Query) != "" {
		q.Set("q", strings.TrimSpace(args.Query))
	}
	if strings.TrimSpace(args.Level) != "" {
		q.Set("level", strings.TrimSpace(args.Level))
	}
	q.Set("limit", strconv.Itoa(args.Limit))

	return s.proxyGETAndReturnJSON(ctx, "/ue/search/actors?"+q.Encode(), args.ProjectName)
}

func (s *Server) toolUEInspectBlueprint(ctx context.Context, rawArgs json.RawMessage) (*ToolCallResult, error) {
	var args struct {
		Path        string `json:"path"`
		ProjectName string `json:"projectName"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}
	args.Path = strings.TrimSpace(args.Path)
	if args.Path == "" {
		return nil, errors.New("path is required")
	}

	q := url.Values{}
	q.Set("path", args.Path)
	return s.proxyGETAndReturnJSON(ctx, "/ue/inspect/blueprint?"+q.Encode(), args.ProjectName)
}

func (s *Server) toolUEFindCppSymbol(ctx context.Context, rawArgs json.RawMessage) (*ToolCallResult, error) {
	var args struct {
		Query       string `json:"query"`
		Symbol      string `json:"symbol"`
		Limit       int    `json:"limit"`
		ProjectName string `json:"projectName"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}
	args.Query = strings.TrimSpace(args.Query)
	args.Symbol = strings.TrimSpace(args.Symbol)
	if args.Query == "" && args.Symbol == "" {
		return nil, errors.New("query or symbol is required")
	}
	if args.Limit <= 0 {
		args.Limit = 25
	}

	q := url.Values{}
	if args.Query != "" {
		q.Set("q", args.Query)
	}
	if args.Symbol != "" {
		q.Set("symbol", args.Symbol)
	}
	q.Set("limit", strconv.Itoa(args.Limit))

	return s.proxyGETAndReturnJSON(ctx, "/ue/search/cpp?"+q.Encode(), args.ProjectName)
}

func (s *Server) toolUEValidateLinks(ctx context.Context, rawArgs json.RawMessage) (*ToolCallResult, error) {
	var args struct {
		URIs        []string `json:"uris"`
		ProjectName string   `json:"projectName"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}
	if len(args.URIs) == 0 {
		return jsonToolResult(map[string]any{
			"allValid": true,
			"results":  []LinkValidationItem{},
		})
	}

	raw, statusCode, err := s.client.UEProxy(ctx, "POST", "/ue/validate-links", map[string]any{
		"uris": args.URIs,
	}, strings.TrimSpace(args.ProjectName))
	if err != nil {
		return nil, err
	}
	if statusCode >= 400 {
		return nil, fmt.Errorf("UE validate-links failed (HTTP %d): %s", statusCode, extractErrorText(raw))
	}

	items := parseLinkValidationResponse(raw, args.URIs)
	warnings := buildValidationWarnings(items)
	allValid := true
	for _, item := range items {
		if !item.Valid {
			allValid = false
			break
		}
	}

	payload := map[string]any{
		"allValid": allValid,
		"results":  items,
	}
	if len(warnings) > 0 {
		payload["warnings"] = warnings
	}
	return jsonToolResult(payload)
}

func (s *Server) toolUECaptureViewport(ctx context.Context, rawArgs json.RawMessage) (*ToolCallResult, error) {
	var args struct {
		Caption     string `json:"caption"`
		ProjectName string `json:"projectName"`
	}
	if err := json.Unmarshal(rawArgs, &args); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}

	raw, statusCode, err := s.client.UEProxy(ctx, "POST", "/ue/capture-viewport", map[string]any{}, strings.TrimSpace(args.ProjectName))
	if err != nil {
		return nil, err
	}
	if statusCode >= 400 {
		return nil, fmt.Errorf("UE capture-viewport failed (HTTP %d): %s", statusCode, extractErrorText(raw))
	}

	var capResp struct {
		OK          *bool  `json:"ok"`
		Error       string `json:"error"`
		ImageBase64 string `json:"imageBase64"`
		PNGBase64   string `json:"pngBase64"`
		CameraURI   string `json:"cameraUri"`
		MapPath     string `json:"mapPath"`
		Width       int    `json:"width"`
		Height      int    `json:"height"`
		Filename    string `json:"filename"`
	}
	if err := json.Unmarshal(unwrapEnvelope(raw), &capResp); err != nil {
		return nil, fmt.Errorf("decode UE capture-viewport response: %w", err)
	}
	if capResp.OK != nil && !*capResp.OK {
		msg := capResp.Error
		if msg == "" {
			msg = "viewport capture failed"
		}
		return nil, errors.New(msg)
	}

	b64 := strings.TrimSpace(capResp.ImageBase64)
	if b64 == "" {
		b64 = strings.TrimSpace(capResp.PNGBase64)
	}
	if idx := strings.Index(b64, ";base64,"); idx >= 0 {
		b64 = b64[idx+len(";base64,"):]
	}
	if b64 == "" {
		return nil, errors.New("UE capture-viewport returned empty imageBase64")
	}

	filename := strings.TrimSpace(capResp.Filename)
	if filename == "" {
		filename = sanitizeViewportFilename(args.Caption)
	}

	uploadRaw, err := s.client.RPC(ctx, "UploadImage", b64, filename)
	if err != nil {
		return nil, fmt.Errorf("upload viewport screenshot to HexNote: %w", err)
	}
	var imageURL string
	if err := json.Unmarshal(uploadRaw, &imageURL); err != nil {
		return nil, fmt.Errorf("decode UploadImage response: %w", err)
	}

	caption := strings.TrimSpace(args.Caption)
	altText := caption
	if altText == "" {
		altText = "Unreal Viewport Capture"
	}
	safeAlt := strings.NewReplacer("[", "\\[", "]", "\\]", "\r", " ", "\n", " ").Replace(altText)

	markdown := fmt.Sprintf("![%s](%s)", safeAlt, imageURL)
	if strings.TrimSpace(capResp.CameraURI) != "" {
		markdown += fmt.Sprintf("\n*[Open camera in Unreal Editor](%s)*", strings.TrimSpace(capResp.CameraURI))
	}

	return jsonToolResult(map[string]any{
		"imageUrl":  imageURL,
		"cameraUri": capResp.CameraURI,
		"caption":   altText,
		"mapPath":   capResp.MapPath,
		"width":     capResp.Width,
		"height":    capResp.Height,
		"filename":  filename,
		"markdown":  markdown,
	})
}

func (s *Server) proxyGETAndReturnJSON(ctx context.Context, endpoint, projectName string) (*ToolCallResult, error) {
	raw, statusCode, err := s.client.UEProxy(ctx, "GET", endpoint, nil, strings.TrimSpace(projectName))
	if err != nil {
		return nil, err
	}
	if statusCode >= 400 {
		return nil, fmt.Errorf("UE request %s failed (HTTP %d): %s", endpoint, statusCode, extractErrorText(raw))
	}
	var decoded any
	if err := json.Unmarshal(unwrapEnvelope(raw), &decoded); err != nil {
		return nil, fmt.Errorf("decode UE response from %s: %w", endpoint, err)
	}
	return jsonToolResult(decoded)
}

func sanitizeViewportFilename(caption string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(caption)) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
		case r == ' ' || r == '-' || r == '_':
			b.WriteByte('-')
		}
		if b.Len() >= 40 {
			break
		}
	}
	stem := strings.Trim(b.String(), "-")
	if stem == "" {
		return "ue-viewport.png"
	}
	return stem + ".png"
}
