package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
)

// ErrUnknownRPCMethod indicates that the requested method is not in the RPC allowlist.
var ErrUnknownRPCMethod = errors.New("unknown RPC method")

// ErrBadRPCArgs indicates invalid JSON arguments or arity mismatch.
var ErrBadRPCArgs = errors.New("invalid RPC arguments")

// allowedRPCMethods strictly enumerates the App methods callable over POST /api/rpc/{Method}.
var allowedRPCMethods = map[string]bool{
	// Auth
	"GetAuthStatus":         true,
	"ImportCredentials":     true,
	"UseBundledCredentials": true,
	"StartOAuthFlow":        true,
	"OnAuthComplete":        true,
	"SignOut":               true,

	// Workspaces
	"GetWorkspaces":               true,
	"GetActiveWorkspace":          true,
	"GetWorkspaceByDriveFolderID": true,
	"CreateWorkspace":             true,
	"SwitchWorkspace":             true,
	"DeleteWorkspace":             true,
	"RenameWorkspace":             true,

	// Drive folder browsing
	"ListDriveFolders":    true,
	"CreateDriveFolder":   true,
	"SearchSharedFolders": true,
	"ResolveFolderLink":   true,

	// Documents
	"CreateDocument":            true,
	"CreateDocumentWithContent": true,
	"GetDocument":               true,
	"GetDocumentWithHash":       true,
	"ResolveDocument":           true,
	"UpdateDocument":            true,
	"RenameDocument":            true,
	"UpdateDocumentExternal":    true,
	"PatchSection":              true,
	"AppendToDocument":          true,
	"DeleteDocument":            true,
	"MoveDocument":              true,
	"MoveDocumentTo":            true,
	"GetDocumentTree":           true,

	// UE Backlinks & Bridge helpers
	"GetBacklinks":       true,
	"RewriteUEReference": true,
	"RebuildUERefsIndex": true,
	"GetServerInfo":      true,
	"GetUEInstances":     true,
	"UEProxy":            true,
	"OpenExternalURL":    true,

	// Labels & Search
	"GetLabels":         true,
	"CreateLabel":       true,
	"DeleteLabel":       true,
	"SetDocumentLabels": true,
	"GetDocumentLabels": true,
	"SearchDocuments":   true,

	// Sync & Collaboration
	"TriggerSync":           true,
	"CheckRemoteUpdates":    true,
	"PublishDocument":       true,
	"ForcePublishDocument":  true,
	"DiscardDraftAndPull":   true,
	"DiscardLocalChanges":   true,
	"KeepEditBase":          true,
	"KeepBothVersions":      true,
	"GetSyncStatus":         true,
	"ShareWorkspace":        true,
	"GetWorkspaceMembers":   true,
	"RemoveWorkspaceMember": true,

	// Version History
	"GetVersionHistory": true,
	"PreviewRevision":   true,
	"RestoreVersion":    true,

	// Export, Settings, Images, Debug
	"ExportWorkspace":      true,
	"ExportWorkspaceToDir": true,
	"GetSettings":          true,
	"UpdateSettings":       true,
	"GetUIState":           true,
	"SetUIState":           true,
	"UploadImage":          true,
	"DumpLogs":             true,
}

// DispatchRPC invokes an allowlisted exported method on target with JSON-encoded positional args.
func DispatchRPC(target any, method string, rawArgs []json.RawMessage) (any, error) {
	if !allowedRPCMethods[method] {
		return nil, fmt.Errorf("%w: %s", ErrUnknownRPCMethod, method)
	}
	if target == nil {
		return nil, fmt.Errorf("RPC target not initialized")
	}

	mv := reflect.ValueOf(target).MethodByName(method)
	if !mv.IsValid() {
		return nil, fmt.Errorf("%w: %s", ErrUnknownRPCMethod, method)
	}

	mt := mv.Type()
	numIn := mt.NumIn()
	if len(rawArgs) != numIn {
		return nil, fmt.Errorf("%w: %s expects %d args, got %d", ErrBadRPCArgs, method, numIn, len(rawArgs))
	}

	inVals := make([]reflect.Value, numIn)
	for i := 0; i < numIn; i++ {
		argType := mt.In(i)
		ptr := reflect.New(argType)
		if len(rawArgs[i]) > 0 && string(rawArgs[i]) != "null" {
			if err := json.Unmarshal(rawArgs[i], ptr.Interface()); err != nil {
				return nil, fmt.Errorf("%w: arg %d (%s): %v", ErrBadRPCArgs, i, argType, err)
			}
		}
		inVals[i] = ptr.Elem()
	}

	out := mv.Call(inVals)
	errInterface := reflect.TypeOf((*error)(nil)).Elem()

	switch len(out) {
	case 0:
		return nil, nil
	case 1:
		if mt.Out(0).Implements(errInterface) {
			if !out[0].IsNil() {
				return nil, out[0].Interface().(error)
			}
			return nil, nil
		}
		return out[0].Interface(), nil
	case 2:
		if mt.Out(1).Implements(errInterface) && !out[1].IsNil() {
			return nil, out[1].Interface().(error)
		}
		return out[0].Interface(), nil
	default:
		return nil, fmt.Errorf("unsupported return arity for %s", method)
	}
}
