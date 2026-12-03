# HexNote + Unreal Engine 5.9 Integration Guide

HexNote integrates directly with **Unreal Engine 5.9** as a docked Editor panel, a bidirectional deep-link bridge (`ue://` and `hexnote://`), a Google Drive team wiki, and a local **Model Context Protocol (MCP)** server for AI coding assistants (Antigravity, Claude Code, Cursor, etc.).

---

## Architecture Overview

```text
+-----------------------------------+          +------------------------------------+
|       Unreal Engine 5.9 Editor    |          |   AI Clients (MCP over stdio)      |
|  - Docked HexNote Tab (SWebBrowser)|         |   Antigravity / Claude Code / Cursor|
|  - Native Drag-Drop & Context Menus|         |   spawns: hexnote.exe --mcp        |
|  - Local FHttpServerModule (127.0.0.1)       +-----------------+------------------+
|  - Writes ue_instances/<hash>.json |                           |
+-----------------+-----------------+                            | HTTP JSON-RPC + Bearer
                  |  HTTPS/HTTP loopback + Bearer                v
                  +---------------------------------> +----------+------------------+
                                                      |   HexNote Local Daemon      |
                                                      |   127.0.0.1:<port>          |
                                                      |   (GUI or --headless)       |
                                                      |   - SQLite + ue:// backlinks|
                                                      |   - WebSocket live sync     |
                                                      |   - Writes server.json      |
                                                      +----------+------------------+
                                                                 |
                                                                 v
                                                      +----------+------------------+
                                                      |   Shared Google Drive Folder|
                                                      |   (.md docs + assets/)      |
                                                      +-----------------------------+
```

### Key Properties
- **Loopback-only security**: Both the HexNote daemon (`%APPDATA%\HexNote\server.json`) and each UE Editor instance (`%APPDATA%\HexNote\ue_instances\<hash>.json`) bind strictly to `127.0.0.1`, require a per-session 64-hex `Authorization: Bearer <token>`, and reject non-loopback `Origin` headers.
- **Portable Markdown storage**: All Unreal references are stored as plain Markdown links (`[BP_Hero](ue://asset/Game/Characters/BP_Hero)`), so your wiki stays 100% readable in Git, Drive, or any text editor.
- **Draft-first AI safety**: AI edits through MCP always save as local **Draft** revisions with SHA-256 optimistic locking (`expectedHash`), automatic `ue://` link validation against live UE, and zero silent overwrites of teammates' published Google Drive pages.

---

## 1. Build HexNote

From the HexNote repository root:

```powershell
wails build -ldflags "-s -w"
```

The built binary is written to `build\bin\hexnote.exe`.

### CLI Flags Reference

| Flag | Purpose |
| --- | --- |
| *(none)* | Launch the desktop Wails GUI **and** the local loopback HTTP/WebSocket daemon. |
| `--headless` | Run only the local HTTP/WebSocket daemon without a desktop window (auto-spawned by UE and `--mcp`). |
| `--port <N>` | Bind the local daemon to a specific port (default `0` = ephemeral free port). |
| `--mcp` | Run the MCP JSON-RPC 2.0 server over `stdin`/`stdout`. Automatically spawns `hexnote.exe --headless` if no daemon is running. |
| `--open-uri <uri>` | Forward a `ue://...` URI to a running Unreal Editor instance or a `hexnote://...` URI to HexNote, then exit. |

---

## 2. Install & Configure the Unreal Engine 5.9 Plugin

### Install into Your Project

Copy `ue-plugin\HexNote\` into your Unreal project's `Plugins\HexNote\` directory (for example `g:\ProjectStealyDann\Plugins\HexNote\`):

```powershell
Copy-Item -Recurse -Force ".\ue-plugin\HexNote" "G:\YourProject\Plugins\HexNote"
```

> **Note:** `HexNote.uplugin` sets `"EnabledByDefault": true`, so Unreal Engine auto-discovers the plugin without requiring manual edits to your `.uproject` file. Do **not** commit `Binaries/` or `Intermediate/` from the plugin directory.

### Compile the Plugin

Build your Editor target using UnrealBuildTool (or let Unreal Editor build it on launch):

```powershell
D:\UE\UE_5.9\Engine\Build\BatchFiles\Build.bat YourProjectEditor Win64 Development "G:\YourProject\YourProject.uproject"
```

### Configure Project Settings

Open your project in Unreal Editor and navigate to **Edit → Project Settings → Plugins → HexNote**. Settings are stored in `Config/DefaultHexNote.ini` (`[/Script/HexNoteEditor.HexNoteSettings]`):

| Setting | Default | Description |
| --- | --- | --- |
| **Workspace Drive Folder ID** (`WorkspaceDriveFolderId`) | *(empty)* | Google Drive folder ID of your team's shared HexNote workspace. Commit `Config/DefaultHexNote.ini` to source control so every teammate binds to the same wiki automatically. |
| **HexNote Executable Path** (`HexNoteExecutablePath`) | *(auto-detect)* | Optional explicit path to `hexnote.exe` (absolute, or relative to the engine binaries folder, which is how the file picker saves it). When set, only this path is used; if it is missing the plugin logs a warning and reports it instead of falling back to another exe. When blank, the plugin checks `Binaries/Win64` beside the plugin, `%LOCALAPPDATA%\HexNote\hexnote.exe`, and `PATH`. |
| **Auto-Start HexNote Daemon** (`AutoStartDaemon`) | `true` | Automatically launches `hexnote.exe --headless` in the background when the HexNote panel opens. |
| **Show Backlinks in Context Menus** (`bShowBacklinksInContextMenu`) | `true` | Queries HexNote for pages referencing the selected Asset, Actor, or Blueprint Graph Node inside editor right-click menus. |

Example `Config/DefaultHexNote.ini`:

```ini
[/Script/HexNoteEditor.HexNoteSettings]
WorkspaceDriveFolderId=1AbCdEfGhIjKlMnOpQrStUvWxYz
AutoStartDaemon=True
bShowBacklinksInContextMenu=True
```

### Using HexNote Inside Unreal Editor

1. Open the docked tab via the **HexNote** button on the Level Editor toolbar or **Window → HexNote**.
2. **Drag & Drop**: Drag assets or folders from the Content Browser—or actors from the World Outliner—directly into the HexNote editor to insert smart `ue://` chips.
3. **Paste Auto-Conversion**: Copy a reference in Unreal (`Ctrl+C` / *Copy Reference*) and paste into HexNote to convert `/Script/Engine.Blueprint'/Game/Characters/BP_Hero.BP_Hero'` into `[BP_Hero](ue://asset/Game/Characters/BP_Hero)`.
4. **Live Fuzzy Picker**: Type `[[` or `@ue:` inside any document to search live Unreal assets, current-level actors, and C++ symbols and insert verified URIs.
5. **Context Menus**: Right-click any Content Browser asset/folder, Outliner actor, Blueprint/Material/BehaviorTree graph node, or Level Viewport options menu and open the **HexNote** submenu to:
   - *Copy Markdown Link*
   - *Insert Reference into Active Page*
   - *Create Doc for This Item*
   - *Open Linked Docs* (live backlinks)
   - *Copy Camera Bookmark to HexNote*
6. **Automatic Rename Repair**: When you rename an asset in Unreal Engine, the plugin queries HexNote backlinks and pops a notification toast with a one-click **Update HexNote Links** action that rewrites affected documents as Drafts.
7. **Viewport Screenshots**: Click the **Capture UE Viewport** toolbar button (or use the `ue_capture_viewport` MCP tool) to capture the active viewport PNG, upload it into HexNote, and insert the image alongside a clickable `ue://camera/...` bookmark.

---

## 3. Canonical Deep-Link URI Reference

| URI Scheme | Example | Editor Action |
| --- | --- | --- |
| `ue://asset/<Path>` | `ue://asset/Game/Characters/BP_Hero?action=open` | Opens asset in its editor (`action=open`) or highlights it in Content Browser (`action=reveal`). Follows Redirectors and `FCoreRedirects`. |
| `ue://folder/<Path>` | `ue://folder/Game/Characters` | Syncs the Content Browser to the folder. |
| `ue://camera/<MapPath>` | `ue://camera/Game/Maps/L_Main?loc=120,-340,210&rot=-15,90,0` | Loads map if needed and moves the Level Editor viewport camera to `loc` / `rot`. |
| `ue://actor/<MapPath>` | `ue://actor/Game/Maps/L_Main?guid=AAAA1111...&label=Guard_01` | Loads map (and loads World Partition / OFPA actor cells on demand), selects actor, and focuses viewport camera. |
| `ue://bp-node/<AssetPath>` | `ue://bp-node/Game/Characters/BP_Hero?graph=EventGraph&node=<NodeGuid>` | Opens the Blueprint / Material / BT graph and focuses the exact `UEdGraphNode` by `NodeGuid`. |
| `ue://cpp/<RelPath>` | `ue://cpp/Source/MyGame/Hero.cpp?symbol=AHero::Tick&line=42` | Navigates to the reflected symbol or project-relative source file/line in your IDE (strictly confined to `ProjectDir/`). |
| `ue://datatable/<AssetPath>` | `ue://datatable/Game/Data/DT_Items?row=Lockpick` | Opens the DataTable editor and focuses the specified row. |
| `ue://tag/<TagName>` | `ue://tag/Gameplay.Stealth.Crouched` | Opens Gameplay Tag lookup / references. |
| `hexnote://doc` | `hexnote://doc?driveId=<FileID>&path=Gameplay/Stealth` | Switches HexNote to the referenced page (portable across teammates). |

---

## 4. Team Collaboration Over Shared Google Drive

HexNote supports real-time-friendly two-person and small-team collaboration over Google Drive (including Shared Drives via `SupportsAllDrives`).

### One-Time Workspace Setup
1. **Owner** creates or selects a Google Drive folder in HexNote and shares it with teammates (**Share** button → add collaborator email as `writer` or `reader`).
   - If your GCP OAuth app is in **Testing** mode, remember to add each teammate's Google account under **Google Cloud Console → APIs & Services → OAuth consent screen → Test users**.
2. Copy the Google Drive folder ID into **Project Settings → Plugins → HexNote → Workspace Drive Folder ID** and commit `Config/DefaultHexNote.ini`.
3. **Teammates** open the Unreal project and open the **HexNote** panel:
   - Sign in with Google once (browser OAuth opens automatically even in headless/embedded mode).
   - HexNote reads `?driveFolderId=...` from `DefaultHexNote.ini` and auto-selects the workspace—or prompts a 1-click **Join Shared Workspace** flow on first run.

### Safe Draft / Sync / Publish Lifecycle
- **Local Drafts**: All manual edits and AI MCP edits save locally in SQLite as `draft` until you explicitly click **Publish** (or call `hexnote_publish_doc`).
- **Pulling Teammate Changes**: HexNote periodically checks for remote Drive updates and shows a badge count on the **Refresh** button. Clicking **Refresh** (or running `hexnote_sync_pull`):
  - Hot-reloads the currently open document automatically if you have no unsaved edits, or shows a non-destructive **Updated on Drive — Reload / Keep Mine** banner if you are mid-edit.
  - Prunes remotely deleted `published` pages, while safely detaching local `draft` pages (clearing `drive_file_id`) so unpublished work is never lost.
- **Pre-Publish Conflict Protection**: Before `PublishDocument` writes to Google Drive, HexNote checks Drive's live `modifiedTime` against your document's last synced timestamp. If a teammate published a newer version, HexNote **blocks the overwrite** and surfaces a conflict modal (in UI) or structured `publish_conflict` error (in MCP) with `lastModifyingUser`, `remoteModifiedAt`, and `remoteContent` so you can merge or explicitly choose **Overwrite Drive** (`ForcePublishDocument`).

---

## 5. AI Assistant Setup (MCP Server)

HexNote ships a built-in, zero-dependency **MCP JSON-RPC 2.0** stdio server (`hexnote.exe --mcp`) supporting MCP protocol versions `2024-11-05` and `2025-03-26`.

You do **not** need to pre-launch HexNote before starting your AI client—`hexnote.exe --mcp` automatically reads `%APPDATA%\HexNote\server.json` and spawns `hexnote.exe --headless` in the background if the daemon isn't already running.

> Replace `D:\\Drivefluence\\build\\bin\\hexnote.exe` below with the actual path to your `hexnote.exe`.

### Antigravity

Add `hexnote` to your Antigravity MCP configuration (`%USERPROFILE%\.gemini\antigravity\mcp_config.json`):

```json
{
  "mcpServers": {
    "hexnote": {
      "command": "D:\\Drivefluence\\build\\bin\\hexnote.exe",
      "args": ["--mcp"]
    }
  }
}
```

### Claude Code

Register via the Claude Code CLI:

```powershell
claude mcp add hexnote -- "D:\Drivefluence\build\bin\hexnote.exe" --mcp
```

Or check a project-scoped `.mcp.json` into your Unreal project root (adjust the path or put `hexnote.exe` on `PATH` so teammates share the config):

```json
{
  "mcpServers": {
    "hexnote": {
      "command": "hexnote.exe",
      "args": ["--mcp"]
    }
  }
}
```

### Cursor

Add `.cursor/mcp.json` in your project root (or global `~/.cursor/mcp.json`):

```json
{
  "mcpServers": {
    "hexnote": {
      "command": "D:\\Drivefluence\\build\\bin\\hexnote.exe",
      "args": ["--mcp"]
    }
  }
}
```

---

## 6. Available MCP Tools

### Workspace & Sync
| Tool | Arguments | Description |
| --- | --- | --- |
| `hexnote_list_workspaces` | *(none)* | Lists all local workspaces and identifies the active workspace. |
| `hexnote_switch_workspace` | `workspaceId?`, `driveFolderId?` | Switches active workspace by local ID or shared Google Drive folder ID. |
| `hexnote_sync_pull` | *(none)* | Pulls teammates' latest published Drive updates & deletions; returns `updatedIds`, `deletedIds`, `detachedIds`. |

### Reading & Discovery
| Tool | Arguments | Description |
| --- | --- | --- |
| `hexnote_get_tree` | *(none)* | Returns the active workspace's folder/document tree. |
| `hexnote_search` | `query` | Full-text search across titles and Markdown content. |
| `hexnote_read_doc` | `docId?`, `path?`, `driveFileId?` | Reads a document and returns `title`, `content`, `contentHash`, `status`, and extracted `ue://` links. |
| `hexnote_get_backlinks` | `targetPath?`, `targetGuid?` | Finds all wiki documents referencing an Unreal asset, C++ file, or Actor/Node GUID. |

### Safe AI Writing (Draft-First + Auto UE Link Validation)
| Tool | Arguments | Description |
| --- | --- | --- |
| `hexnote_create_doc` | `title`, `parentId?`, `parentPath?`, `content?`, `isFolder?`, `projectName?` | Creates a new **Draft** document/folder and live-validates all `ue://` links against Unreal Editor when online. |
| `hexnote_update_doc` | `docId`, `content`, `title?`, `expectedHash?`, `projectName?` | Replaces document content with `expectedHash` optimistic locking, keeps **Draft**, emits live UI sync (`doc:external-update`), and validates `ue://` links. |
| `hexnote_patch_section` | `docId`, `heading`, `content`, `expectedHash?`, `projectName?` | Updates or inserts a single Markdown heading section while preserving Mermaid diagrams, images, and other sections. Stays **Draft** and validates `ue://` links. |
| `hexnote_append_doc` | `docId`, `content`, `expectedHash?`, `projectName?` | Appends Markdown safely with `expectedHash` locking, keeps **Draft**, and validates `ue://` links. |
| `hexnote_publish_doc` | `docId`, `force?` (default `false`) | Publishes a Draft to Google Drive with pre-publish conflict detection. Surfaces `publish_conflict` (`remoteModifiedAt`, `lastModifyingUser`, `remoteContent`) instead of overwriting unless `force: true` is explicitly passed. |

### Unreal Engine Grounding Tools
| Tool | Arguments | Description |
| --- | --- | --- |
| `ue_status` | `projectName?` | Lists connected Unreal Editor instances, active map, and current selection. |
| `ue_search_assets` | `query`, `class?`, `limit?`, `projectName?` | Searches live UE Asset Registry and returns verified `ue://asset/...` URIs. |
| `ue_search_actors` | `query?`, `level?`, `limit?`, `projectName?` | Searches level actors (including World Partition descriptors) and returns verified `ue://actor/...?guid=...` URIs. |
| `ue_inspect_blueprint` | `path`, `projectName?` | Inspects Blueprint variables, functions, graphs, and exact `ue://bp-node/...?graph=...&node=...` URIs with real `NodeGuid`s. |
| `ue_find_cpp_symbol` | `query?`, `symbol?`, `limit?`, `projectName?` | Searches `Source/` and reflected UClass/UFunction symbols for verified `ue://cpp/Source/...` URIs. |
| `ue_validate_links` | `uris[]`, `projectName?` | Batch-validates `ue://` URIs against live Unreal Editor, returning validity, redirect URIs, and suggestions. |
| `ue_capture_viewport` | `caption?`, `projectName?` | Captures the active UE viewport PNG, uploads it into HexNote, and returns ready-to-embed Markdown with the image + clickable `ue://camera/...` bookmark. |

### Recommended AI Authoring Workflow
1. Run `hexnote_sync_pull` before editing shared docs so you have your teammate's latest published state.
2. Ground Unreal references with `ue_search_assets`, `ue_search_actors`, `ue_inspect_blueprint`, and `ue_find_cpp_symbol` instead of guessing paths or GUIDs.
3. Read existing pages with `hexnote_read_doc` to obtain `contentHash`.
4. Prefer `hexnote_patch_section` (passing `expectedHash`) when updating existing docs so diagrams and unrelated sections remain untouched.
5. Inspect `linkValidation` / `warnings` in the tool output and fix any broken or redirected `ue://` links before finishing.
6. Leave pages in **Draft** for human review inside Unreal Editor, or call `hexnote_publish_doc` when explicitly asked to publish.

---

## 7. Troubleshooting

- **HexNote panel in UE shows "Daemon not running"**:
  - Verify `hexnote.exe` exists at **Project Settings → Plugins → HexNote → HexNote Executable Path**, and that it is a build of the `HexNoteUE` branch. Older builds ignore `--headless`, so the panel times out waiting for the daemon.
  - Check `%APPDATA%\HexNote\server.json`; if a crashed process left a stale file behind, restarting HexNote replaces it automatically.
- **MCP tools report Unreal Editor is offline**:
  - Make sure Unreal Editor is open with the `HexNote` plugin enabled (check **Edit → Plugins → Documentation → HexNote**).
  - Verify `%APPDATA%\HexNote\ue_instances\` contains a `.json` file for your active project. Commandlet runs (`UnrealEditor-Cmd.exe`) intentionally skip registering instance files so they never clobber a running Editor.
- **Publish fails with `publish_conflict`**:
  - A teammate published a newer version to Google Drive since your last sync. Pull changes with **Refresh** (`hexnote_sync_pull`) or compare `remoteContent` in the conflict dialog before overwriting.
- **World Partition actor link doesn't select immediately**:
  - `ue://actor/...?guid=...` resolves unloaded OFPA actors through `UWorldPartition` and pins the actor descriptor while focusing it. Ensure the URI includes the `guid` query parameter (automatically included by `ue_search_actors`, drag-drop, and context menus).
