export namespace models {

	export interface AuthStatus {
	    hasCredentials: boolean;
	    isSignedIn: boolean;
	    userEmail?: string;
	    sessionExpired?: boolean;
	    offline?: boolean;
	    mode?: string;
	    bundledAvailable?: boolean;
	}

	export interface BacklinkResult {
	    documentId: string;
	    title: string;
	    driveFileId?: string;
	    refType: string;
	    rawUri: string;
	}

	export interface Document {
	    id: string;
	    title: string;
	    content: string;
	    parentId: string;
	    workspaceId?: string;
	    driveFileId?: string;
	    sortOrder: number;
	    isFolder: boolean;
	    isDirty: boolean;
	    status: string;
	    createdAt: any;
	    updatedAt: any;
	    driveModifiedAt?: any;
	}

	export interface DocumentWithHash {
	    contentHash: string;
	    ueLinks: Array<string>;
	    linkValidation?: Array<models.UELinkValidation>;
	}

	export interface DriveFolder {
	    id: string;
	    name: string;
	    parentId?: string;
	}

	export interface HashConflictError {
	    documentId: string;
	    expectedHash: string;
	    currentHash: string;
	}

	export interface Label {
	    id: string;
	    name: string;
	    color: string;
	}

	export interface PublishConflictError {
	    documentId: string;
	    remoteModifiedAt: any;
	    lastModifyingUser?: string;
	    remoteContent: string;
	}

	export interface RemoteUpdateSummary {
	    count: number;
	    titles: Array<string>;
	}

	export interface RestoreResult {
	    document: models.Document;
	    backupId?: string;
	    backupTitle?: string;
	}

	export interface Revision {
	    revisionId: string;
	    modifiedTime: string;
	    size: number;
	    lastModifyingUser?: string;
	}

	export interface SearchResult {
	    id: string;
	    title: string;
	    snippet: string;
	}

	export interface ServerInfo {
	    port: number;
	    token: string;
	    pid: number;
	    version: string;
	}

	export interface Settings {
	    syncIntervalSecs: number;
	    theme: string;
	    autoSaveDelaySecs: number;
	}

	export interface SyncResult {
	    updatedIds: Array<string>;
	    deletedIds: Array<string>;
	    detachedIds: Array<string>;
	}

	export interface SyncStatus {
	    state: string;
	    message: string;
	    lastSynced?: any;
	}

	export interface TreeNode {
	    document: models.Document;
	    children: Array<models.TreeNode>;
	}

	export interface UEInstance {
	    projectName: string;
	    uprojectPath: string;
	    port: number;
	    token?: string;
	    pid: number;
	    engineVersion?: string;
	    workspaceDriveFolderId?: string;
	}

	export interface UELinkValidation {
	    uri: string;
	    valid: boolean;
	    redirectUri?: string;
	    suggestion?: string;
	    reason?: string;
	}

	export interface UERef {
	    documentId: string;
	    workspaceId: string;
	    refType: string;
	    targetPath: string;
	    targetGuid?: string;
	    rawUri: string;
	}

	export interface Workspace {
	    id: string;
	    name: string;
	    driveFolderId: string;
	    driveFolderUrl: string;
	    lastSyncedAt?: any;
	    createdAt: any;
	    isActive: boolean;
	    access?: string;
	}

	export interface WorkspaceMember {
	    id: string;
	    workspaceId: string;
	    email: string;
	    role: string;
	    displayName: string;
	    permissionId: string;
	}

}
