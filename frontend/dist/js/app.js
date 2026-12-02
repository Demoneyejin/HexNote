// HexNote - Main Application Logic
// Uses window.HexAPI (Wails WebView2 + HTTP/WS daemon) and window.HexUE / window.HexUELinks

(function () {
    'use strict';

    // === State ===
    var editor = null;
    var currentDocId = null;
    var saveTimeout = null;
    var tree = [];
    var expandedFolders = new Set();
    var currentFolderPath = [{ id: 'root', name: 'My Drive' }];
    var activeWorkspace = null;
    var autoSaveDelay = 2000;
    var selectedRevisionId = null;
    var lastKnownContent = '';  // tracks the last content loaded/saved to DB — prevents auto-save from re-dirtying unchanged docs
    var lastKnownTitle = '';    // same, for the title — a title-only edit must still count as a change
    var isApplyingExternalUpdate = false;
    var pendingExternalUpdate = null;
    var pendingConflict = null;
    var pendingUEJoinFolder = null;
    var startupRoutingHandled = false;
    var remoteCheckTimer = null;
    var currentThemeSetting = 'system';

    // === View Management ===
    var ALL_VIEWS = ['view-credentials', 'view-signin', 'view-path-choice', 'view-workspaces', 'view-onboarding', 'view-join', 'view-editor'];

    function showView(viewId) {
        ALL_VIEWS.forEach(function (id) {
            var el = document.getElementById(id);
            if (!el) return;
            if (id !== viewId) {
                el.classList.add('hidden');
                el.classList.remove('view-enter');
            } else {
                el.classList.remove('hidden');
                el.classList.remove('view-enter');
                requestAnimationFrame(function () { el.classList.add('view-enter'); });
            }
        });
        if (viewId !== 'view-editor') {
            stopRemoteUpdatePolling();
        }
    }

    // === Toast Notification System ===
    function showToast(message, type, durationMs) {
        type = type || 'info';
        durationMs = durationMs || 4000;
        var container = document.getElementById('toast-container');
        if (!container) return;
        var toast = document.createElement('div');
        toast.className = 'toast toast-' + type;
        toast.textContent = message;
        container.appendChild(toast);
        requestAnimationFrame(function () { toast.classList.add('toast-visible'); });
        setTimeout(function () {
            toast.classList.remove('toast-visible');
            toast.addEventListener('transitionend', function () { toast.remove(); });
            setTimeout(function () { if (toast.parentNode) toast.remove(); }, 400);
        }, durationMs);
    }

    // === CEF-Safe Prompt & Confirm Modals (window.prompt/confirm can be blocked in UE CEF) ===
    var activePromptResolver = null;

    function openPromptModal(opts) {
        return new Promise(function (resolve) {
            var modal = document.getElementById('hex-prompt-modal');
            var titleEl = document.getElementById('hex-prompt-title');
            var msgEl = document.getElementById('hex-prompt-message');
            var inputEl = document.getElementById('hex-prompt-input');
            var okBtn = document.getElementById('btn-hex-prompt-ok');

            if (activePromptResolver) {
                activePromptResolver(null);
            }

            titleEl.textContent = opts.title || 'Confirm';
            if (opts.message) {
                msgEl.textContent = opts.message;
                msgEl.classList.remove('hidden');
            } else {
                msgEl.classList.add('hidden');
            }

            if (opts.isInput) {
                inputEl.value = opts.defaultValue || '';
                inputEl.placeholder = opts.placeholder || '';
                inputEl.classList.remove('hidden');
            } else {
                inputEl.classList.add('hidden');
            }

            okBtn.textContent = opts.okLabel || 'OK';
            okBtn.className = opts.danger ? 'btn-danger' : 'btn-primary';

            activePromptResolver = function (accepted) {
                activePromptResolver = null;
                modal.classList.add('hidden');
                if (opts.isInput) {
                    resolve(accepted ? inputEl.value : null);
                } else {
                    resolve(!!accepted);
                }
            };

            modal.classList.remove('hidden');
            if (opts.isInput) {
                inputEl.focus();
                inputEl.select();
            } else {
                okBtn.focus();
            }
        });
    }

    function showInputModal(title, defaultValue, placeholder) {
        return openPromptModal({ title: title, defaultValue: defaultValue, placeholder: placeholder, isInput: true, okLabel: 'Save' });
    }

    function showConfirmModal(title, message, okLabel, danger) {
        return openPromptModal({ title: title, message: message, isInput: false, okLabel: okLabel || 'Confirm', danger: !!danger });
    }

    function bindPromptModalEvents() {
        var modal = document.getElementById('hex-prompt-modal');
        var inputEl = document.getElementById('hex-prompt-input');
        document.getElementById('btn-hex-prompt-ok').addEventListener('click', function () {
            if (activePromptResolver) activePromptResolver(true);
        });
        document.getElementById('btn-hex-prompt-cancel').addEventListener('click', function () {
            if (activePromptResolver) activePromptResolver(false);
        });
        document.getElementById('btn-close-hex-prompt').addEventListener('click', function () {
            if (activePromptResolver) activePromptResolver(false);
        });
        modal.addEventListener('keydown', function (e) {
            if (modal.classList.contains('hidden')) return;
            if (e.key === 'Escape') {
                e.preventDefault();
                if (activePromptResolver) activePromptResolver(false);
            } else if (e.key === 'Enter' && document.activeElement === inputEl) {
                e.preventDefault();
                if (activePromptResolver) activePromptResolver(true);
            }
        });
    }

    // === Theme ===
    function applyTheme(theme) {
        currentThemeSetting = theme || 'system';
        var effective = currentThemeSetting;
        if (effective === 'system' && window.HexAPI && window.HexAPI.isEmbeddedUE()) {
            effective = 'ue-slate';
        }
        if (effective === 'ue-slate') {
            // Set data-theme="dark" too so mermaid-block.js renders dark diagrams natively
            document.documentElement.setAttribute('data-theme', 'dark');
            document.documentElement.setAttribute('data-ue-slate', 'true');
        } else if (effective === 'dark') {
            document.documentElement.setAttribute('data-theme', 'dark');
            document.documentElement.removeAttribute('data-ue-slate');
        } else if (effective === 'light') {
            document.documentElement.setAttribute('data-theme', 'light');
            document.documentElement.removeAttribute('data-ue-slate');
        } else {
            document.documentElement.removeAttribute('data-theme');
            document.documentElement.removeAttribute('data-ue-slate');
        }
        updateEditorDarkMode();
    }

    function updateEditorDarkMode() {
        var isDark = false;
        var manualTheme = document.documentElement.getAttribute('data-theme');
        if (manualTheme === 'dark' || document.documentElement.getAttribute('data-ue-slate') === 'true') {
            isDark = true;
        } else if (manualTheme === 'light') {
            isDark = false;
        } else {
            isDark = window.matchMedia && window.matchMedia('(prefers-color-scheme: dark)').matches;
        }
        document.body.classList.toggle('dark-editor', isDark);
    }

    if (window.matchMedia) {
        window.matchMedia('(prefers-color-scheme: dark)').addEventListener('change', updateEditorDarkMode);
    }

    // === Sidebar Drawer (Embedded UE & Narrow Pane Support) ===
    function setSidebarDrawerOpen(open) {
        var layout = document.getElementById('app-layout');
        var backdrop = document.getElementById('sidebar-backdrop');
        if (!layout) return;
        layout.classList.toggle('sidebar-open', !!open);
        if (backdrop) backdrop.classList.toggle('hidden', !open);
    }

    function toggleSidebarDrawer() {
        var layout = document.getElementById('app-layout');
        if (!layout) return;
        setSidebarDrawerOpen(!layout.classList.contains('sidebar-open'));
    }

    function isNarrowDrawerMode() {
        return document.body.classList.contains('embed-ue') || window.innerWidth <= 760;
    }

    // === Boot (Dual-Host via HexAPI.ready) ===
    function startBoot() {
        window.HexAPI.ready().then(init);
    }

    if (document.readyState === 'loading') {
        document.addEventListener('DOMContentLoaded', startBoot);
    } else {
        startBoot();
    }

    async function init() {
        if (window.HexAPI.isEmbeddedUE()) {
            document.body.classList.add('embed-ue');
        }

        bindGlobalEvents();
        bindBackendEvents();

        // Load settings and apply theme (defaults to UE Slate Dark when embedded in UE)
        try {
            var settings = await window.HexAPI.call('GetSettings');
            if (settings) {
                applyTheme(settings.theme);
                if (settings.autoSaveDelaySecs > 0) {
                    autoSaveDelay = settings.autoSaveDelaySecs * 1000;
                }
            } else {
                applyTheme('system');
            }
        } catch (e) {
            applyTheme('system');
        }

        updateEditorDarkMode();
        await routeToCorrectView();
    }

    async function routeToCorrectView() {
        try {
            var status = await window.HexAPI.call('GetAuthStatus');

            if (!status.hasCredentials) {
                showView('view-credentials');
                return;
            }
            if (!status.isSignedIn) {
                showView('view-signin');
                return;
            }

            // Signed in — show user email everywhere
            var email = status.userEmail || '';
            document.getElementById('user-email-display').textContent = email;
            document.querySelectorAll('.user-badge').forEach(function (el) {
                el.textContent = email;
                el.title = email;
            });

            var workspaces = await window.HexAPI.call('GetWorkspaces');

            // Auto-select workspace by ?driveFolderId=... when launched from Unreal Engine
            var startupFolderId = !startupRoutingHandled ? window.HexAPI.getStartupDriveFolderId() : '';
            var startupDoc = !startupRoutingHandled ? window.HexAPI.getStartupDocParams() : null;
            if (startupFolderId) {
                startupRoutingHandled = true;
                var matchedWs = null;
                try {
                    matchedWs = await window.HexAPI.call('GetWorkspaceByDriveFolderID', startupFolderId);
                } catch (e) { /* fallback to local list scan */ }
                if (!matchedWs && Array.isArray(workspaces)) {
                    for (var i = 0; i < workspaces.length; i++) {
                        if (workspaces[i].driveFolderId === startupFolderId) {
                            matchedWs = workspaces[i];
                            break;
                        }
                    }
                }
                if (matchedWs && matchedWs.id) {
                    await openWorkspace(matchedWs.id);
                    if (startupDoc && (startupDoc.docId || startupDoc.driveFileId || startupDoc.path)) {
                        await openDocumentByRef(startupDoc);
                    }
                    return;
                }

                // Not yet joined locally — show workspaces/path-choice underneath and prompt 1-click Join
                if (!workspaces || workspaces.length === 0) {
                    showView('view-path-choice');
                } else {
                    showWorkspacesView(workspaces);
                }
                await promptOneClickJoinWorkspace(startupFolderId);
                return;
            }

            // If launched with ?docId / ?driveFileId / ?path without driveFolderId, open active/first workspace
            if (!startupRoutingHandled && startupDoc && (startupDoc.docId || startupDoc.driveFileId || startupDoc.path)) {
                startupRoutingHandled = true;
                var activeWs = null;
                try { activeWs = await window.HexAPI.call('GetActiveWorkspace'); } catch (e) { /* ignore */ }
                var targetWs = activeWs || (workspaces && workspaces.length ? workspaces[0] : null);
                if (targetWs && targetWs.id) {
                    await openWorkspace(targetWs.id);
                    await openDocumentByRef(startupDoc);
                    return;
                }
            }

            // If embedded in UE and there is already an active workspace (or single workspace), open it directly
            if (!startupRoutingHandled && window.HexAPI.isEmbeddedUE() && workspaces && workspaces.length > 0) {
                startupRoutingHandled = true;
                var curWs = null;
                try { curWs = await window.HexAPI.call('GetActiveWorkspace'); } catch (e) { /* ignore */ }
                var pick = curWs || (workspaces.length === 1 ? workspaces[0] : null);
                if (pick && pick.id) {
                    await openWorkspace(pick.id);
                    return;
                }
            }

            if (!workspaces || workspaces.length === 0) {
                showView('view-path-choice');
            } else {
                showWorkspacesView(workspaces);
            }
        } catch (e) {
            console.error('Route error:', e);
            showView('view-credentials');
        }
    }

    // === 1-Click Join Workspace Prompt (UE ?driveFolderId=...) ===
    async function promptOneClickJoinWorkspace(driveFolderId) {
        var modal = document.getElementById('ue-join-modal');
        var descEl = document.getElementById('ue-join-folder-desc');
        var nameInput = document.getElementById('ue-join-ws-name');
        var confirmBtn = document.getElementById('btn-ue-join-confirm');

        pendingUEJoinFolder = { id: driveFolderId, name: 'Unreal Project Wiki' };
        descEl.textContent = 'Looking up shared Google Drive folder for this Unreal project...';
        nameInput.value = '';
        confirmBtn.disabled = true;
        modal.classList.remove('hidden');

        try {
            var folderUrl = 'https://drive.google.com/drive/folders/' + driveFolderId;
            var folder = await window.HexAPI.call('ResolveFolderLink', folderUrl);
            var folderName = (folder && folder.name) ? folder.name : 'Unreal Project Wiki';
            pendingUEJoinFolder = { id: (folder && folder.id) || driveFolderId, name: folderName };
            descEl.textContent = 'This Unreal project uses the shared Google Drive folder "' + folderName + '". Join it with one click to sync pages and Unreal links.';
            nameInput.value = folderName;
            confirmBtn.disabled = false;
        } catch (e) {
            descEl.textContent = 'Could not automatically inspect Drive folder (' + (e.message || e) + '). You can still join by ID or choose another workspace.';
            nameInput.value = 'Unreal Project Wiki';
            confirmBtn.disabled = false;
        }
    }

    function bindUEJoinModalEvents() {
        var modal = document.getElementById('ue-join-modal');
        function closeJoinModal() {
            modal.classList.add('hidden');
            pendingUEJoinFolder = null;
        }
        document.getElementById('btn-close-ue-join').addEventListener('click', closeJoinModal);
        document.getElementById('btn-ue-join-other').addEventListener('click', closeJoinModal);
        document.getElementById('btn-ue-join-confirm').addEventListener('click', async function () {
            if (!pendingUEJoinFolder) return;
            var btn = this;
            btn.disabled = true;
            var wsName = document.getElementById('ue-join-ws-name').value.trim() || pendingUEJoinFolder.name || 'Unreal Project Wiki';
            try {
                var ws = await window.HexAPI.call('CreateWorkspace', wsName, pendingUEJoinFolder.id);
                closeJoinModal();
                showToast('Joined workspace "' + wsName + '"', 'success');
                if (ws && ws.id) {
                    await openWorkspace(ws.id);
                } else {
                    var list = await window.HexAPI.call('GetWorkspaces');
                    showWorkspacesView(list);
                }
            } catch (e) {
                showToast('Error joining workspace: ' + (e.message || e), 'error');
                btn.disabled = false;
            }
        });
    }

    // === Credentials View ===
    function bindCredentialsEvents() {
        document.getElementById('btn-save-credentials').addEventListener('click', async function () {
            var json = document.getElementById('credentials-json').value.trim();
            var errEl = document.getElementById('credentials-error');
            errEl.classList.add('hidden');

            if (!json) {
                errEl.textContent = 'Please paste your credentials JSON.';
                errEl.classList.remove('hidden');
                return;
            }
            try {
                await window.HexAPI.call('ImportCredentials', json);
                showView('view-signin');
            } catch (e) {
                errEl.textContent = 'Error: ' + (e.message || e);
                errEl.classList.remove('hidden');
            }
        });

        document.getElementById('link-gcp').addEventListener('click', function (e) {
            e.preventDefault();
            window.HexAPI.openExternalURL('https://console.cloud.google.com/apis/credentials');
        });
    }

    // === Sign In View ===
    function bindSigninEvents() {
        document.getElementById('btn-google-signin').addEventListener('click', async function () {
            var waitEl = document.getElementById('signin-waiting');
            var errEl = document.getElementById('signin-error');
            waitEl.classList.remove('hidden');
            errEl.classList.add('hidden');

            try {
                await window.HexAPI.call('StartOAuthFlow');
            } catch (e) {
                errEl.textContent = 'Error: ' + (e.message || e);
                errEl.classList.remove('hidden');
                waitEl.classList.add('hidden');
            }
        });

        document.getElementById('btn-custom-credentials').addEventListener('click', function () {
            showView('view-credentials');
        });
    }

    // === Backend Real-Time Events (Wails EventsOn + WebSocket via HexAPI.on) ===
    function bindBackendEvents() {
        window.HexAPI.on('auth:complete', async function () {
            await window.HexAPI.call('OnAuthComplete');
            await routeToCorrectView();
        });

        window.HexAPI.on('auth:error', function (msg) {
            var errEl = document.getElementById('signin-error');
            errEl.textContent = 'Auth error: ' + (typeof msg === 'string' ? msg : JSON.stringify(msg));
            errEl.classList.remove('hidden');
            document.getElementById('signin-waiting').classList.add('hidden');
        });

        window.HexAPI.on('notification', function (data) {
            if (data && data.message) {
                showToast(data.message, data.level || 'info');
            }
        });

        window.HexAPI.on('settings:changed', function (s) {
            if (s && s.theme) applyTheme(s.theme);
            if (s && s.autoSaveDelaySecs > 0) autoSaveDelay = s.autoSaveDelaySecs * 1000;
        });

        window.HexAPI.on('tree:changed', function () {
            if (activeWorkspace) loadTree();
        });

        // Drive Sync Updates (hot-reload open doc or show non-destructive banner; close if deleted)
        window.HexAPI.on('sync:docs-updated', async function (payload) {
            var updatedIds = [];
            var deletedIds = [];
            if (Array.isArray(payload)) {
                updatedIds = payload;
            } else if (payload && typeof payload === 'object') {
                updatedIds = Array.isArray(payload.updatedIds) ? payload.updatedIds : [];
                deletedIds = Array.isArray(payload.deletedIds) ? payload.deletedIds : [];
            }

            updateRemoteUpdatesBadge(0, []);
            await loadTree();

            if (!currentDocId) return;

            if (deletedIds.indexOf(currentDocId) !== -1) {
                closeCurrentEditor();
                showToast('This page was deleted on Google Drive', 'warning', 5000);
                return;
            }

            if (updatedIds.indexOf(currentDocId) !== -1) {
                try {
                    var fresh = await window.HexAPI.call('GetDocument', currentDocId);
                    if (!fresh) return;
                    if (!window.__hexnoteHasUnsaved) {
                        applyDocumentToEditorAtomically(fresh);
                        showToast('Reloaded latest changes from Drive', 'info', 2500);
                    } else {
                        showDocUpdateBanner('Updated on Drive while you have unsaved edits.', 'Reload', {
                            source: 'drive',
                            doc: fresh,
                        });
                    }
                } catch (e) {
                    console.error('sync:docs-updated reload error:', e);
                }
            }
        });

        // AI / MCP / Other Window External Document Updates
        window.HexAPI.on('doc:external-update', async function (data) {
            if (activeWorkspace) loadTree();
            if (!data || !data.docId || data.docId !== currentDocId) return;

            var source = data.source || 'external';
            var isAI = source === 'ai';
            var docPayload = {
                id: data.docId,
                title: data.title,
                content: data.content,
                status: 'draft',
                driveFileId: null,
            };

            // Preserve driveFileId metadata from tree if available
            var node = findTreeNode(tree, data.docId);
            if (node && node.document) {
                docPayload.driveFileId = node.document.driveFileId || '';
                if (docPayload.title === undefined) docPayload.title = node.document.title;
            }

            if (!window.__hexnoteHasUnsaved) {
                applyDocumentToEditorAtomically(docPayload);
                showToast(isAI ? 'Updated by AI' : 'Updated externally', 'info', 2500);
            } else {
                var label = isAI ? 'AI updated this doc' : 'This doc was updated externally';
                showDocUpdateBanner(label + ' while you have unsaved changes.', 'Apply', {
                    source: source,
                    doc: docPayload,
                });
            }
        });

        // Unreal Engine -> Open Document in HexNote
        window.HexAPI.on('ue:open-doc', function (data) {
            if (!data) return;
            openDocumentByRef({
                docId: data.docId || '',
                driveFileId: data.driveFileId || '',
                path: data.path || '',
            });
        });

        // Unreal Engine -> Insert Reference into Active Page
        window.HexAPI.on('ue:insert-ref', function (data) {
            if (!data || !window.HexUELinks) return;
            var refs = (Array.isArray(data.refs) && data.refs.length)
                ? data.refs
                : (data.uri ? [{ uri: data.uri, label: data.label, refType: data.refType }] : []);
            if (refs.length) {
                window.HexUELinks.insertRefs(refs);
            }
        });

        // Teammate pushed new changes to Drive
        window.HexAPI.on('collab:remote-updates', function (data) {
            if (!data) return;
            updateRemoteUpdatesBadge(data.count || 0, data.titles || []);
        });

        // When WebSocket reconnects in HTTP/UE mode, refresh UE status
        window.HexAPI.on('ws:connected', function () {
            if (window.HexUELinks) window.HexUELinks.refreshUEStatus();
        });
    }

    // === Non-Destructive External / Drive Update Banner ===
    function showDocUpdateBanner(message, applyLabel, payload) {
        clearTimeout(saveTimeout);
        pendingExternalUpdate = payload;
        var banner = document.getElementById('doc-update-banner');
        var textEl = document.getElementById('doc-update-banner-text');
        var applyBtn = document.getElementById('btn-banner-apply');
        if (!banner) return;
        textEl.textContent = message;
        applyBtn.textContent = applyLabel || 'Apply';
        banner.classList.remove('hidden');
    }

    function hideDocUpdateBanner() {
        pendingExternalUpdate = null;
        var banner = document.getElementById('doc-update-banner');
        if (banner) banner.classList.add('hidden');
    }

    function bindBannerEvents() {
        document.getElementById('btn-banner-apply').addEventListener('click', function () {
            if (!pendingExternalUpdate || !pendingExternalUpdate.doc) {
                hideDocUpdateBanner();
                return;
            }
            var doc = pendingExternalUpdate.doc;
            var src = pendingExternalUpdate.source;
            hideDocUpdateBanner();
            applyDocumentToEditorAtomically(doc);
            showToast(src === 'drive' ? 'Reloaded Drive version' : 'Applied external update', 'success', 2500);
        });

        document.getElementById('btn-banner-keep').addEventListener('click', function () {
            hideDocUpdateBanner();
            saveNow();
            showToast('Kept your local edits', 'info', 2000);
        });
    }

    // Atomically replaces editor content + title + baseline without letting auto-save clobber it.
    function applyDocumentToEditorAtomically(doc) {
        if (!doc || !editor) return;
        clearTimeout(saveTimeout);
        isApplyingExternalUpdate = true;
        try {
            lastKnownTitle = doc.title || '';
            document.getElementById('doc-title').value = lastKnownTitle;
            editor.commands.setContent(doc.content || '', false);
            // Capture TipTap's normalized Markdown output as the baseline so minor syntax
            // differences (e.g. `*` vs `-` lists) never falsely dirty read-only docs on switch.
            lastKnownContent = (editor.storage && editor.storage.markdown)
                ? editor.storage.markdown.getMarkdown()
                : (doc.content || '');
            window.__hexnoteHasUnsaved = false;
            setSaveStatus('Saved');
            updatePublishButtonForDoc(doc);
        } finally {
            isApplyingExternalUpdate = false;
        }
        hideDocUpdateBanner();
        if (window.HexUELinks) {
            window.HexUELinks.validateDocumentLinks();
        }
    }

    function updatePublishButtonForDoc(doc) {
        var publishBtn = document.getElementById('btn-publish');
        if (!publishBtn) return;
        if (doc && doc.status === 'draft') {
            publishBtn.style.display = '';
            publishBtn.textContent = doc.driveFileId ? 'Publish Changes' : 'Publish';
        } else {
            publishBtn.style.display = 'none';
        }
    }

    function closeCurrentEditor() {
        currentDocId = null;
        window.__hexnoteHasUnsaved = false;
        clearTimeout(saveTimeout);
        hideDocUpdateBanner();
        document.getElementById('editor-container').classList.add('hidden');
        updateEmptyState();
    }

    // === Remote Updates Badge ===
    function updateRemoteUpdatesBadge(count, titles) {
        var badge = document.getElementById('sync-remote-badge');
        var btn = document.getElementById('btn-sync');
        if (!badge || !btn) return;
        if (count > 0) {
            badge.textContent = count > 9 ? '9+' : String(count);
            badge.classList.remove('hidden');
            var summary = (titles && titles.length)
                ? 'Remote updates available (' + count + '): ' + titles.slice(0, 5).join(', ')
                : count + ' remote update' + (count === 1 ? '' : 's') + ' available — click to sync';
            btn.title = summary;
        } else {
            badge.classList.add('hidden');
            badge.textContent = '';
            btn.title = 'Sync with Drive';
        }
    }

    function startRemoteUpdatePolling() {
        stopRemoteUpdatePolling();
        remoteCheckTimer = setInterval(function () {
            if (!activeWorkspace || document.hidden) return;
            window.HexAPI.call('CheckRemoteUpdates').catch(function () { /* silent background check */ });
        }, 60000);
    }

    function stopRemoteUpdatePolling() {
        if (remoteCheckTimer) {
            clearInterval(remoteCheckTimer);
            remoteCheckTimer = null;
        }
    }

    // === Workspaces View ===
    function showWorkspacesView(workspaces) {
        showView('view-workspaces');
        var grid = document.getElementById('workspace-grid');
        var noWs = document.getElementById('no-workspaces');

        if (!workspaces || workspaces.length === 0) {
            grid.innerHTML = '';
            noWs.classList.remove('hidden');
            return;
        }

        noWs.classList.add('hidden');
        grid.innerHTML = workspaces.map(function (ws) {
            var synced = ws.lastSyncedAt ? 'Last synced: ' + new Date(ws.lastSyncedAt).toLocaleString() : 'Never synced';
            return '<div class="workspace-card" data-id="' + escapeHtml(ws.id) + '" data-name="' + escapeHtml(ws.name) + '">' +
                '<div class="workspace-card-body">' +
                '<h3>' + escapeHtml(ws.name) + '</h3>' +
                '<p class="workspace-meta">' + escapeHtml(synced) + '</p>' +
                '</div>' +
                '<button class="ws-menu-btn" data-id="' + escapeHtml(ws.id) + '" data-name="' + escapeHtml(ws.name) + '" title="Options">\u22EE</button>' +
                '</div>';
        }).join('');

        grid.querySelectorAll('.workspace-card').forEach(function (card) {
            card.addEventListener('click', function (e) {
                if (e.target.closest('.ws-menu-btn')) return;
                openWorkspace(card.dataset.id);
            });
        });

        grid.querySelectorAll('.ws-menu-btn').forEach(function (btn) {
            btn.addEventListener('click', function (e) {
                e.stopPropagation();
                showWsContextMenu(e, btn.dataset.id, btn.dataset.name);
            });
        });

        grid.querySelectorAll('.workspace-card').forEach(function (card) {
            card.addEventListener('contextmenu', function (e) {
                e.preventDefault();
                e.stopPropagation();
                showWsContextMenu(e, card.dataset.id, card.dataset.name);
            });
        });

        grid.oncontextmenu = function (e) {
            if (e.target.closest('.workspace-card')) return;
            e.preventDefault();
            showWsContextMenu(e, null, null);
        };
    }

    var wsContextTargetId = null;
    var wsContextTargetName = null;

    function showWsContextMenu(e, wsId, wsName) {
        wsContextTargetId = wsId;
        wsContextTargetName = wsName;
        var menu = document.getElementById('ws-context-menu');
        menu.style.top = e.clientY + 'px';
        menu.style.left = e.clientX + 'px';
        menu.classList.remove('hidden');

        var isCard = !!wsId;
        menu.querySelector('[data-action="ws-open"]').style.display = isCard ? '' : 'none';
        menu.querySelector('[data-action="ws-rename"]').style.display = isCard ? '' : 'none';
        menu.querySelector('[data-action="ws-permissions"]').style.display = isCard ? '' : 'none';
        menu.querySelector('[data-action="ws-delete"]').style.display = isCard ? '' : 'none';
        menu.querySelector('[data-action="ws-new"]').style.display = isCard ? 'none' : '';
        var sep = menu.querySelector('hr');
        if (sep) sep.style.display = isCard ? '' : 'none';
    }

    async function onWsContextAction(e) {
        var action = e.target.dataset.action;
        document.getElementById('ws-context-menu').classList.add('hidden');
        var targetId = wsContextTargetId;
        var targetName = wsContextTargetName;
        wsContextTargetId = null;
        wsContextTargetName = null;

        switch (action) {
            case 'ws-open':
                if (targetId) openWorkspace(targetId);
                break;
            case 'ws-rename':
                if (!targetId) break;
                var newName = await showInputModal('Rename Workspace', targetName, 'Workspace name');
                if (newName && newName.trim()) {
                    await window.HexAPI.call('RenameWorkspace', targetId, newName.trim());
                    var ws = await window.HexAPI.call('GetWorkspaces');
                    showWorkspacesView(ws);
                }
                break;
            case 'ws-delete':
                if (!targetId) break;
                var okDel = await showConfirmModal(
                    'Delete Workspace',
                    'Delete workspace "' + targetName + '"? Local data will be removed. Google Drive folder is not affected.',
                    'Delete',
                    true
                );
                if (okDel) {
                    await window.HexAPI.call('DeleteWorkspace', targetId);
                    var ws2 = await window.HexAPI.call('GetWorkspaces');
                    showWorkspacesView(ws2);
                }
                break;
            case 'ws-new':
                document.getElementById('btn-add-workspace').click();
                break;
            case 'ws-permissions':
                if (!targetId) break;
                await openWorkspace(targetId);
                document.getElementById('sharing-modal').classList.remove('hidden');
                loadMembers();
                break;
        }
    }

    async function doSignOut() {
        await window.HexAPI.call('SignOut');
        showView('view-signin');
    }

    function bindWorkspacesEvents() {
        document.getElementById('btn-add-workspace').addEventListener('click', function () {
            showView('view-path-choice');
        });

        document.getElementById('btn-signout').addEventListener('click', doSignOut);

        document.querySelectorAll('#ws-context-menu button').forEach(function (btn) {
            btn.addEventListener('click', onWsContextAction);
        });
        document.addEventListener('click', function () {
            document.getElementById('ws-context-menu').classList.add('hidden');
        });
    }

    async function openWorkspace(wsId) {
        try {
            activeWorkspace = await window.HexAPI.call('SwitchWorkspace', wsId);
            showView('view-editor');
            document.getElementById('workspace-title').textContent = activeWorkspace.name;
            initEditorIfNeeded();
            currentDocId = null;
            hideDocUpdateBanner();
            document.getElementById('editor-container').classList.add('hidden');
            document.getElementById('empty-state').classList.remove('hidden');
            setSidebarDrawerOpen(false);
            updateRemoteUpdatesBadge(0, []);
            await loadTree();
            startRemoteUpdatePolling();
            triggerSync();
        } catch (e) {
            console.error('Open workspace error:', e);
            showToast('Failed to open workspace', 'error');
        }
    }

    // === Path Choice (Create vs Join) ===
    function bindPathChoiceEvents() {
        document.getElementById('btn-path-create').addEventListener('click', function () {
            currentFolderPath = [{ id: 'root', name: 'My Drive' }];
            showView('view-onboarding');
            loadFolders('root');
        });

        document.getElementById('btn-path-join').addEventListener('click', function () {
            showView('view-join');
            loadSharedFolders('');
        });

        document.getElementById('btn-signout-pathchoice').addEventListener('click', doSignOut);
    }

    // === Onboarding (Create Workspace) ===
    function bindOnboardingEvents() {
        document.getElementById('btn-create-drive-folder').addEventListener('click', async function () {
            var name = document.getElementById('new-folder-name').value.trim();
            if (!name) return;
            var parentId = currentFolderPath[currentFolderPath.length - 1].id;
            try {
                await window.HexAPI.call('CreateDriveFolder', name, parentId);
                document.getElementById('new-folder-name').value = '';
                loadFolders(parentId);
                showToast('Folder created', 'success');
            } catch (e) {
                showToast('Error creating folder: ' + (e.message || e), 'error');
            }
        });

        document.getElementById('btn-select-folder').addEventListener('click', async function () {
            var name = document.getElementById('workspace-name').value.trim();
            var current = currentFolderPath[currentFolderPath.length - 1];
            if (!name) name = current.name;
            try {
                await window.HexAPI.call('CreateWorkspace', name, current.id);
                var workspaces = await window.HexAPI.call('GetWorkspaces');
                showToast('Workspace created!', 'success');
                showWorkspacesView(workspaces);
            } catch (e) {
                showToast('Error creating workspace: ' + (e.message || e), 'error');
            }
        });

        document.getElementById('btn-back-to-workspaces').addEventListener('click', async function () {
            var workspaces = await window.HexAPI.call('GetWorkspaces');
            if (!workspaces || workspaces.length === 0) {
                showView('view-path-choice');
            } else {
                showWorkspacesView(workspaces);
            }
        });
    }

    // === Join Shared Workspace ===
    var selectedSharedFolder = null;

    function bindJoinEvents() {
        var searchTimeout;
        document.getElementById('shared-search-input').addEventListener('input', function () {
            clearTimeout(searchTimeout);
            var query = this.value.trim();
            searchTimeout = setTimeout(function () { loadSharedFolders(query); }, 300);
        });

        document.getElementById('btn-resolve-link').addEventListener('click', async function () {
            var link = document.getElementById('paste-folder-link').value.trim();
            var resultEl = document.getElementById('paste-link-result');
            if (!link) return;
            resultEl.textContent = 'Looking up folder...';
            resultEl.classList.remove('hidden');
            try {
                var folder = await window.HexAPI.call('ResolveFolderLink', link);
                selectedSharedFolder = { id: folder.id, name: folder.name };
                resultEl.textContent = 'Found: ' + folder.name;
                resultEl.className = 'status-text status-success';
                document.getElementById('join-workspace-name').placeholder = folder.name;
                document.getElementById('btn-join-select').disabled = false;
                document.querySelectorAll('#shared-folder-list .folder-item').forEach(function (b) { b.classList.remove('selected'); });
            } catch (e) {
                resultEl.textContent = 'Error: ' + (e.message || e);
                resultEl.className = 'status-text error-text';
                selectedSharedFolder = null;
                document.getElementById('btn-join-select').disabled = true;
            }
        });

        document.getElementById('paste-folder-link').addEventListener('keydown', function (e) {
            if (e.key === 'Enter') { e.preventDefault(); document.getElementById('btn-resolve-link').click(); }
        });

        document.getElementById('btn-join-select').addEventListener('click', async function () {
            if (!selectedSharedFolder) return;
            var name = document.getElementById('join-workspace-name').value.trim() || selectedSharedFolder.name;
            try {
                await window.HexAPI.call('CreateWorkspace', name, selectedSharedFolder.id);
                var workspaces = await window.HexAPI.call('GetWorkspaces');
                showToast('Workspace joined!', 'success');
                showWorkspacesView(workspaces);
            } catch (e) {
                showToast('Error joining workspace: ' + (e.message || e), 'error');
            }
        });

        document.getElementById('btn-back-to-path-choice').addEventListener('click', function () {
            showView('view-path-choice');
        });

        document.getElementById('btn-signout-join').addEventListener('click', doSignOut);
    }

    async function loadSharedFolders(query) {
        var listEl = document.getElementById('shared-folder-list');
        var loadingEl = document.getElementById('shared-folder-loading');
        listEl.innerHTML = '';
        loadingEl.classList.remove('hidden');
        selectedSharedFolder = null;
        document.getElementById('btn-join-select').disabled = true;

        try {
            var folders = await window.HexAPI.call('SearchSharedFolders', query);
            loadingEl.classList.add('hidden');

            if (!folders || folders.length === 0) {
                listEl.innerHTML = '<div class="folder-empty">No shared folders found.' + (query ? ' Try a different search.' : '') + '</div>';
                return;
            }

            listEl.innerHTML = folders.map(function (f) {
                return '<button class="folder-item" data-id="' + escapeHtml(f.id) + '" data-name="' + escapeHtml(f.name) + '">' +
                    '<svg width="20" height="20" viewBox="0 0 16 16" fill="none"><path d="M2 4h4l2 2h6v7H2V4z" stroke="currentColor" stroke-width="1.5" stroke-linejoin="round"/></svg>' +
                    '<span>' + escapeHtml(f.name) + '</span>' +
                    '<span class="folder-shared-badge">Shared</span>' +
                    '</button>';
            }).join('');

            listEl.querySelectorAll('.folder-item').forEach(function (btn) {
                btn.addEventListener('click', function () {
                    listEl.querySelectorAll('.folder-item').forEach(function (b) { b.classList.remove('selected'); });
                    btn.classList.add('selected');
                    selectedSharedFolder = { id: btn.dataset.id, name: btn.dataset.name };
                    document.getElementById('join-workspace-name').placeholder = btn.dataset.name;
                    document.getElementById('btn-join-select').disabled = false;
                });
            });
        } catch (e) {
            loadingEl.classList.add('hidden');
            listEl.innerHTML = '<div class="folder-empty">Error loading shared folders: ' + escapeHtml(e.message || String(e)) + '</div>';
        }
    }

    async function loadFolders(parentId) {
        var listEl = document.getElementById('folder-list');
        var loadingEl = document.getElementById('folder-loading');
        listEl.innerHTML = '';
        loadingEl.classList.remove('hidden');

        try {
            var folders = await window.HexAPI.call('ListDriveFolders', parentId);
            loadingEl.classList.add('hidden');

            if (!folders || folders.length === 0) {
                listEl.innerHTML = '<div class="folder-empty">No subfolders. You can create one or use this folder.</div>';
                return;
            }

            listEl.innerHTML = folders.map(function (f) {
                return '<button class="folder-item" data-id="' + escapeHtml(f.id) + '" data-name="' + escapeHtml(f.name) + '">' +
                    '<svg width="20" height="20" viewBox="0 0 16 16" fill="none"><path d="M2 4h4l2 2h6v7H2V4z" stroke="currentColor" stroke-width="1.5" stroke-linejoin="round"/></svg>' +
                    '<span>' + escapeHtml(f.name) + '</span>' +
                    '</button>';
            }).join('');

            listEl.querySelectorAll('.folder-item').forEach(function (btn) {
                btn.addEventListener('click', function () {
                    currentFolderPath.push({ id: btn.dataset.id, name: btn.dataset.name });
                    renderBreadcrumb();
                    loadFolders(btn.dataset.id);
                });
            });
        } catch (e) {
            loadingEl.classList.add('hidden');
            listEl.innerHTML = '<div class="folder-empty">Error loading folders: ' + escapeHtml(e.message || String(e)) + '</div>';
        }
    }

    function renderBreadcrumb() {
        var el = document.getElementById('folder-breadcrumb');
        el.innerHTML = currentFolderPath.map(function (item, i) {
            return '<button class="breadcrumb-item" data-idx="' + i + '">' + escapeHtml(item.name) + '</button>';
        }).join(' <span class="breadcrumb-sep">/</span> ');

        el.querySelectorAll('.breadcrumb-item').forEach(function (btn) {
            btn.addEventListener('click', function () {
                var idx = parseInt(btn.dataset.idx, 10);
                currentFolderPath = currentFolderPath.slice(0, idx + 1);
                renderBreadcrumb();
                loadFolders(currentFolderPath[idx].id);
            });
        });
    }

    // === Editor View ===

    function initEditorIfNeeded() {
        if (editor) return;

        editor = new TipTap.Editor({
            element: document.getElementById('editor'),
            extensions: [
                TipTap.StarterKit,
                TipTap.Image.configure({ inline: false, allowBase64: false, HTMLAttributes: { draggable: 'true' } }),
                TipTap.Placeholder.configure({ placeholder: 'Start writing... (Type [[ or @ue: to link Unreal assets)' }),
                TipTap.Table.configure({ resizable: true }),
                TipTap.TableRow,
                TipTap.TableCell,
                TipTap.TableHeader,
                TipTap.TaskList,
                TipTap.TaskItem.configure({ nested: true }),
                TipTap.Link.configure({ openOnClick: false, protocols: ['ue', 'hexnote'] }),
                TipTap.Markdown,
            ],
            onUpdate: function () { onEditorChange(); },
            editorProps: {
                handleDrop: function (view, event, slice, moved) {
                    if (moved) return false;
                    var files = imageFilesOf(event.dataTransfer && event.dataTransfer.files);
                    if (!files.length) return false;
                    event.preventDefault();
                    var hit = view.posAtCoords({ left: event.clientX, top: event.clientY });
                    handleImageFiles(files, hit ? hit.pos : null);
                    return true;
                },
                handlePaste: function (view, event) {
                    var items = (event.clipboardData && event.clipboardData.items) || [];
                    var files = [];
                    for (var i = 0; i < items.length; i++) {
                        if (items[i].kind === 'file' && items[i].type.indexOf('image/') === 0) {
                            var f = items[i].getAsFile();
                            if (f) files.push(f);
                        }
                    }
                    if (!files.length) return false;
                    event.preventDefault();
                    handleImageFiles(files, null);
                    return true;
                },
            },
        });

        // Render ```mermaid code blocks as diagrams
        HexMermaid.attach(editor);

        // Attach Unreal smart links, hover popover, paste converter, [[ / @ue: picker & drop receiver
        if (window.HexUELinks) {
            window.HexUELinks.attach(editor, {
                onToast: showToast,
                onOpenHexNoteLink: function (parsed) { openDocumentByRef(parsed); },
                isDocOpen: function () { return !!currentDocId; },
            });
        }

        buildEditorToolbar();
    }

    function imageFilesOf(fileList) {
        return Array.prototype.filter.call(fileList || [], function (f) {
            return f && f.type && f.type.indexOf('image/') === 0;
        });
    }

    async function handleImageFiles(files, pos) {
        files = imageFilesOf(files);
        var nodes = [];
        for (var i = 0; i < files.length; i++) {
            var url = await uploadImageBlob(files[i]);
            if (url) nodes.push({ type: 'image', attrs: { src: url, alt: files[i].name || 'image' } });
        }
        if (!nodes.length || !editor) return;

        var docSize = editor.state.doc.content.size;
        var at = (typeof pos === 'number') ? pos : editor.state.selection.to;
        at = Math.max(0, Math.min(at, docSize));
        editor.chain().focus().insertContentAt(at, nodes).run();
    }

    async function uploadImageBlob(blob) {
        return new Promise(function (resolve) {
            var reader = new FileReader();
            reader.onload = async function () {
                try {
                    var base64 = reader.result.split(',')[1];
                    var url = await window.HexAPI.call('UploadImage', base64, blob.name || 'image.png');
                    url = url.replace(/^\/+/, '/');
                    resolve(url);
                } catch (e) {
                    showToast('Image upload failed: ' + (e.message || e), 'error');
                    resolve(null);
                }
            };
            reader.readAsDataURL(blob);
        });
    }

    function buildEditorToolbar() {
        var toolbar = document.createElement('div');
        toolbar.className = 'editor-toolbar';

        var linkSvg = '<svg width="14" height="14" viewBox="0 0 16 16" fill="none"><path d="M6.5 9.5l3-3M5 7.5L3.75 8.75a2.5 2.5 0 003.5 3.5L8.5 11M11 8.5l1.25-1.25a2.5 2.5 0 00-3.5-3.5L7.5 5" stroke="currentColor" stroke-width="1.5" stroke-linecap="round"/></svg>';
        var camSvg = '<svg width="14" height="14" viewBox="0 0 16 16" fill="none"><path d="M2 5.5A1.5 1.5 0 013.5 4h1.3l.9-1.5h4.6l.9 1.5h1.3A1.5 1.5 0 0114 5.5v6.5a1.5 1.5 0 01-1.5 1.5h-9A1.5 1.5 0 012 12V5.5z" stroke="currentColor" stroke-width="1.4"/><circle cx="8" cy="8.7" r="2.2" stroke="currentColor" stroke-width="1.4"/></svg>';

        var groups = [
            [
                { label: 'H1', cmd: function () { editor.chain().focus().toggleHeading({ level: 1 }).run(); }, active: function () { return editor.isActive('heading', { level: 1 }); } },
                { label: 'H2', cmd: function () { editor.chain().focus().toggleHeading({ level: 2 }).run(); }, active: function () { return editor.isActive('heading', { level: 2 }); } },
                { label: 'H3', cmd: function () { editor.chain().focus().toggleHeading({ level: 3 }).run(); }, active: function () { return editor.isActive('heading', { level: 3 }); } },
            ],
            [
                { label: 'B', cmd: function () { editor.chain().focus().toggleBold().run(); }, active: function () { return editor.isActive('bold'); }, style: 'font-weight:bold' },
                { label: 'I', cmd: function () { editor.chain().focus().toggleItalic().run(); }, active: function () { return editor.isActive('italic'); }, style: 'font-style:italic' },
                { label: 'S', cmd: function () { editor.chain().focus().toggleStrike().run(); }, active: function () { return editor.isActive('strike'); }, style: 'text-decoration:line-through' },
                { label: '<>', cmd: function () { editor.chain().focus().toggleCode().run(); }, active: function () { return editor.isActive('code'); } },
            ],
            [
                { label: '\u2014', title: 'Horizontal Rule', cmd: function () { editor.chain().focus().setHorizontalRule().run(); } },
                { label: '\u201C', title: 'Blockquote', cmd: function () { editor.chain().focus().toggleBlockquote().run(); }, active: function () { return editor.isActive('blockquote'); } },
            ],
            [
                { label: '\u2022', title: 'Bullet List', cmd: function () { editor.chain().focus().toggleBulletList().run(); }, active: function () { return editor.isActive('bulletList'); } },
                { label: '1.', title: 'Ordered List', cmd: function () { editor.chain().focus().toggleOrderedList().run(); }, active: function () { return editor.isActive('orderedList'); } },
                { label: '\u2611', title: 'Task List', cmd: function () { editor.chain().focus().toggleTaskList().run(); }, active: function () { return editor.isActive('taskList'); } },
            ],
            [
                { label: '\u229E', title: 'Table', cmd: function () { editor.chain().focus().insertTable({ rows: 3, cols: 3, withHeaderRow: true }).run(); } },
                {
                    label: '\uD83D\uDDBC', title: 'Image', cmd: function () {
                        var input = document.createElement('input');
                        input.type = 'file';
                        input.accept = 'image/*';
                        input.multiple = true;
                        input.onchange = function () { handleImageFiles(input.files, null); };
                        input.click();
                    }
                },
                {
                    html: linkSvg, title: 'Insert Link', cmd: function () {
                        if (window.HexUELinks) window.HexUELinks.openInsertLinkDialog();
                    }, active: function () { return editor.isActive('link'); }
                },
            ],
            [
                { label: '{}', title: 'Code Block', cmd: function () { editor.chain().focus().toggleCodeBlock().run(); }, active: function () { return editor.isActive('codeBlock'); } },
                { label: '\u2387', title: 'Mermaid Diagram', cmd: function () { HexMermaid.insert(editor); }, active: function () { return HexMermaid.isActive(editor); } },
            ],
            [
                {
                    label: 'UE Ref', title: 'Insert Unreal Reference ([[ or @ue:)', className: 'toolbar-btn-ue', cmd: function () {
                        if (window.HexUELinks) window.HexUELinks.openPicker();
                    }
                },
                {
                    html: camSvg, title: 'Capture Unreal Viewport', className: 'toolbar-btn-ue', cmd: function () {
                        if (window.HexUELinks) window.HexUELinks.captureAndInsertViewport();
                    }
                },
            ],
        ];

        groups.forEach(function (group, gi) {
            if (gi > 0) {
                var sep = document.createElement('span');
                sep.className = 'toolbar-sep';
                toolbar.appendChild(sep);
            }
            group.forEach(function (btn) {
                var el = document.createElement('button');
                el.type = 'button';
                el.className = 'toolbar-btn' + (btn.className ? ' ' + btn.className : '');
                if (btn.html) el.innerHTML = btn.html;
                else el.textContent = btn.label;
                el.title = btn.title || btn.label;
                if (btn.style) el.setAttribute('style', btn.style);
                el.addEventListener('click', function (e) { e.preventDefault(); btn.cmd(); updateToolbarState(); });
                toolbar.appendChild(el);
            });
        });

        var editorEl = document.getElementById('editor');
        editorEl.parentNode.insertBefore(toolbar, editorEl);

        editor.on('selectionUpdate', updateToolbarState);
        editor.on('update', updateToolbarState);

        function updateToolbarState() {
            var buttons = toolbar.querySelectorAll('.toolbar-btn');
            var idx = 0;
            groups.forEach(function (group) {
                group.forEach(function (btn) {
                    if (buttons[idx]) {
                        if (btn.active && btn.active()) {
                            buttons[idx].classList.add('active');
                        } else {
                            buttons[idx].classList.remove('active');
                        }
                    }
                    idx++;
                });
            });
        }
    }

    function bindEditorEvents() {
        document.getElementById('btn-new-page').addEventListener('click', function () { createDocument('', false); });
        document.getElementById('btn-new-folder').addEventListener('click', function () { createDocument('', true); });
        document.getElementById('btn-create-first').addEventListener('click', function () { createDocument('', false); });
        document.getElementById('btn-delete-doc').addEventListener('click', deleteCurrentDoc);

        // Sidebar drawer toggles for embedded UE / narrow panes
        document.getElementById('btn-toggle-sidebar').addEventListener('click', toggleSidebarDrawer);
        document.getElementById('btn-toggle-sidebar-empty').addEventListener('click', toggleSidebarDrawer);
        document.getElementById('btn-close-sidebar').addEventListener('click', function () { setSidebarDrawerOpen(false); });
        document.getElementById('sidebar-backdrop').addEventListener('click', function () { setSidebarDrawerOpen(false); });

        // Click UE status pill to manually refresh connection status
        document.getElementById('ue-status-badge').addEventListener('click', async function () {
            if (!window.HexUELinks) return;
            var status = await window.HexUELinks.refreshUEStatus();
            if (status && status.connected) {
                showToast('Connected to ' + (status.projectName || 'Unreal Engine'), 'success', 2000);
            } else {
                showToast('Unreal Engine Editor not detected', 'info', 2500);
            }
        });

        document.getElementById('doc-title').addEventListener('input', onTitleChange);
        document.getElementById('doc-title').addEventListener('keydown', function (e) {
            if (e.key === 'Enter') { e.preventDefault(); if (editor) editor.commands.focus(); }
        });

        var searchTimeout;
        document.getElementById('search-input').addEventListener('input', function () {
            clearTimeout(searchTimeout);
            searchTimeout = setTimeout(doSearch, 300);
        });
        document.getElementById('search-input').addEventListener('blur', function () {
            setTimeout(function () { document.getElementById('search-results').classList.add('hidden'); }, 200);
        });

        document.addEventListener('click', function () { document.getElementById('context-menu').classList.add('hidden'); });
        document.querySelectorAll('#context-menu button').forEach(function (btn) {
            btn.addEventListener('click', onContextAction);
        });

        var pageTreeEl = document.getElementById('page-tree');
        if (pageTreeEl) {
            pageTreeEl.addEventListener('contextmenu', function (e) {
                if (e.target.closest('.tree-item')) return;
                e.preventDefault();
                showContextMenu(e, null);
            });
        }

        // Capture phase Ctrl+S for save
        document.addEventListener('keydown', function (e) {
            if ((e.ctrlKey || e.metaKey) && e.key === 's') {
                e.preventDefault();
                e.stopImmediatePropagation();
                saveNow();
            }
        }, true);

        document.getElementById('btn-back-ws').addEventListener('click', async function () {
            if (currentDocId) await saveNow();
            currentDocId = null;
            activeWorkspace = null;
            stopRemoteUpdatePolling();
            var workspaces = await window.HexAPI.call('GetWorkspaces');
            showWorkspacesView(workspaces);
        });

        document.getElementById('btn-sync').addEventListener('click', triggerSync);
        document.getElementById('btn-publish').addEventListener('click', publishCurrentDoc);

        document.getElementById('btn-share').addEventListener('click', function () {
            document.getElementById('sharing-modal').classList.remove('hidden');
            loadMembers();
        });

        document.getElementById('btn-history').addEventListener('click', openVersionHistory);
    }

    // === Sync, Publish & Conflict Resolution ===
    async function triggerSync() {
        var syncBtn = document.getElementById('btn-sync');
        var statusEl = document.getElementById('sync-status-text');
        syncBtn.classList.add('syncing');
        statusEl.textContent = 'Refreshing...';
        try {
            await window.HexAPI.call('TriggerSync');
            statusEl.textContent = 'Up to date';
            updateRemoteUpdatesBadge(0, []);
            showToast('Refreshed from Drive', 'success');
            await loadTree();
        } catch (e) {
            statusEl.textContent = 'Refresh error';
            showToast('Refresh failed: ' + (e.message || e), 'error');
        } finally {
            syncBtn.classList.remove('syncing');
        }
    }

    async function publishCurrentDoc() {
        if (!currentDocId) return;
        await saveNow();
        var btn = document.getElementById('btn-publish');
        btn.disabled = true;
        btn.textContent = 'Publishing...';
        try {
            await window.HexAPI.call('PublishDocument', currentDocId);
            showToast('Published to Drive', 'success');
            btn.style.display = 'none';
            await loadTree();
        } catch (e) {
            if (e && e.conflict) {
                openConflictModal(currentDocId, e.conflict);
            } else {
                showToast('Publish failed: ' + (e.message || e), 'error');
            }
        } finally {
            btn.disabled = false;
            if (btn.style.display !== 'none') {
                btn.textContent = 'Publish Changes';
            } else {
                btn.textContent = 'Publish';
            }
        }
    }

    function openConflictModal(docId, conflict) {
        pendingConflict = { docId: docId, conflict: conflict };
        var modal = document.getElementById('conflict-modal');
        var metaEl = document.getElementById('conflict-meta');
        var localEl = document.getElementById('conflict-local-content');
        var remoteEl = document.getElementById('conflict-remote-content');

        var who = conflict.lastModifyingUser || 'A collaborator';
        var when = conflict.remoteModifiedAt ? new Date(conflict.remoteModifiedAt).toLocaleString() : 'recently';
        metaEl.textContent = who + ' updated this page on Google Drive (' + when + ') after your last sync. Choose how to resolve:';

        localEl.textContent = editor ? editor.storage.markdown.getMarkdown() : lastKnownContent;
        remoteEl.textContent = conflict.remoteContent != null ? conflict.remoteContent : '(Unable to load remote preview)';

        modal.classList.remove('hidden');
    }

    function bindConflictModalEvents() {
        var modal = document.getElementById('conflict-modal');
        function closeConflictModal() {
            modal.classList.add('hidden');
            pendingConflict = null;
        }

        document.getElementById('btn-close-conflict').addEventListener('click', closeConflictModal);
        document.getElementById('btn-conflict-cancel').addEventListener('click', closeConflictModal);

        document.getElementById('btn-conflict-overwrite').addEventListener('click', async function () {
            if (!pendingConflict) return;
            var docId = pendingConflict.docId;
            var btn = this;
            btn.disabled = true;
            try {
                await window.HexAPI.call('ForcePublishDocument', docId);
                closeConflictModal();
                var pubBtn = document.getElementById('btn-publish');
                if (pubBtn) pubBtn.style.display = 'none';
                showToast('Overwrote Google Drive with your local draft', 'success');
                await loadTree();
            } catch (e) {
                showToast('Force publish failed: ' + (e.message || e), 'error');
            } finally {
                btn.disabled = false;
            }
        });

        document.getElementById('btn-conflict-pull').addEventListener('click', async function () {
            if (!pendingConflict) return;
            var docId = pendingConflict.docId;
            var btn = this;
            btn.disabled = true;
            try {
                var updated = await window.HexAPI.call('DiscardDraftAndPull', docId);
                closeConflictModal();
                applyDocumentToEditorAtomically(updated);
                showToast('Replaced local draft with Google Drive version', 'info');
                await loadTree();
            } catch (e) {
                showToast('Failed to pull remote version: ' + (e.message || e), 'error');
            } finally {
                btn.disabled = false;
            }
        });
    }

    // === Sharing Modal ===
    function bindSharingEvents() {
        document.getElementById('btn-close-sharing').addEventListener('click', function () {
            document.getElementById('sharing-modal').classList.add('hidden');
        });

        document.getElementById('btn-share-invite').addEventListener('click', async function () {
            var email = document.getElementById('share-email').value.trim();
            var role = document.getElementById('share-role').value;
            if (!email || !activeWorkspace) return;
            try {
                await window.HexAPI.call('ShareWorkspace', activeWorkspace.id, email, role);
                document.getElementById('share-email').value = '';
                showToast('Invitation sent to ' + email, 'success');
                loadMembers();
            } catch (e) {
                showToast('Error sharing: ' + (e.message || e), 'error');
            }
        });
    }

    async function loadMembers() {
        if (!activeWorkspace) return;
        var listEl = document.getElementById('member-list');
        try {
            var members = await window.HexAPI.call('GetWorkspaceMembers', activeWorkspace.id);
            if (!members || members.length === 0) {
                listEl.innerHTML = '<p class="member-empty">No collaborators yet.</p>';
                return;
            }
            listEl.innerHTML = members.map(function (m) {
                return '<div class="member-item">' +
                    '<div><strong>' + escapeHtml(m.displayName || m.email) + '</strong>' +
                    (m.displayName ? '<br><span class="text-muted">' + escapeHtml(m.email) + '</span>' : '') +
                    '</div>' +
                    '<span class="member-role">' + escapeHtml(m.role) + '</span>' +
                    (m.role !== 'owner' ? '<button class="btn-icon btn-danger member-remove" data-email="' + escapeHtml(m.email) + '">&times;</button>' : '') +
                    '</div>';
            }).join('');

            listEl.querySelectorAll('.member-remove').forEach(function (btn) {
                btn.addEventListener('click', async function () {
                    await window.HexAPI.call('RemoveWorkspaceMember', activeWorkspace.id, btn.dataset.email);
                    loadMembers();
                });
            });
        } catch (e) {
            listEl.innerHTML = '<p class="member-empty">Error loading members.</p>';
        }
    }

    // === Version History ===
    async function openVersionHistory() {
        if (!currentDocId) {
            showToast('Select a document first', 'warning');
            return;
        }
        var modal = document.getElementById('history-modal');
        var listEl = document.getElementById('history-list');
        var previewEl = document.getElementById('history-preview');
        previewEl.classList.add('hidden');
        listEl.innerHTML = '<div class="skeleton-row"></div><div class="skeleton-row"></div><div class="skeleton-row"></div>';
        modal.classList.remove('hidden');
        selectedRevisionId = null;

        try {
            var revisions = await window.HexAPI.call('GetVersionHistory', currentDocId);
            if (!revisions || revisions.length === 0) {
                listEl.innerHTML = '<p class="history-empty">No version history available. Sync to Drive first to enable version tracking.</p>';
                return;
            }
            listEl.innerHTML = revisions.map(function (r) {
                var date = new Date(r.modifiedTime).toLocaleString();
                var user = r.lastModifyingUser || 'Unknown';
                var sizeKB = Math.round((r.size || 0) / 1024);
                return '<button class="history-item" data-rev="' + escapeHtml(r.revisionId) + '">' +
                    '<span class="history-item-date">' + escapeHtml(date) + '</span>' +
                    '<span class="history-item-user">' + escapeHtml(user) + '</span>' +
                    '<span class="history-item-size">' + sizeKB + ' KB</span>' +
                    '</button>';
            }).join('');

            listEl.querySelectorAll('.history-item').forEach(function (btn) {
                btn.addEventListener('click', async function () {
                    listEl.querySelectorAll('.history-item').forEach(function (b) { b.classList.remove('active'); });
                    btn.classList.add('active');
                    selectedRevisionId = btn.dataset.rev;
                    previewEl.classList.remove('hidden');
                    document.getElementById('history-preview-date').textContent = btn.querySelector('.history-item-date').textContent;
                    document.getElementById('history-preview-content').textContent = 'Loading...';
                    try {
                        var content = await window.HexAPI.call('PreviewRevision', currentDocId, selectedRevisionId);
                        document.getElementById('history-preview-content').textContent = content;
                    } catch (e) {
                        document.getElementById('history-preview-content').textContent = 'Error loading revision: ' + (e.message || e);
                    }
                });
            });
        } catch (e) {
            listEl.innerHTML = '<p class="history-empty">' + escapeHtml(e.message || 'Error loading history') + '</p>';
        }
    }

    function bindHistoryEvents() {
        document.getElementById('btn-close-history').addEventListener('click', function () {
            document.getElementById('history-modal').classList.add('hidden');
        });

        document.getElementById('btn-restore-version').addEventListener('click', async function () {
            if (!currentDocId || !selectedRevisionId) return;
            var ok = await showConfirmModal('Restore Version', 'Restore this version? Your current content will be replaced.', 'Restore', false);
            if (!ok) return;
            try {
                var doc = await window.HexAPI.call('RestoreVersion', currentDocId, selectedRevisionId);
                applyDocumentToEditorAtomically(doc);
                document.getElementById('history-modal').classList.add('hidden');
                showToast('Version restored', 'success');
            } catch (e) {
                showToast('Error restoring version: ' + (e.message || e), 'error');
            }
        });
    }

    // === Settings ===
    function bindSettingsEvents() {
        document.getElementById('btn-settings').addEventListener('click', async function () {
            try {
                var s = await window.HexAPI.call('GetSettings');
                document.getElementById('setting-theme').value = (s && s.theme) || 'system';
                document.getElementById('setting-autosave').value = (s && s.autoSaveDelaySecs) || 2;
                document.getElementById('settings-modal').classList.remove('hidden');
            } catch (e) {
                showToast('Error loading settings', 'error');
            }
        });

        document.getElementById('btn-close-settings').addEventListener('click', function () {
            document.getElementById('settings-modal').classList.add('hidden');
        });

        document.getElementById('btn-save-settings').addEventListener('click', async function () {
            var theme = document.getElementById('setting-theme').value;
            var autosave = parseInt(document.getElementById('setting-autosave').value, 10) || 2;
            try {
                await window.HexAPI.call('UpdateSettings', 0, theme, autosave);
                applyTheme(theme);
                autoSaveDelay = autosave * 1000;
                document.getElementById('settings-modal').classList.add('hidden');
                showToast('Settings saved', 'success');
            } catch (e) {
                showToast('Error saving settings: ' + (e.message || e), 'error');
            }
        });

        document.getElementById('btn-export-workspace').addEventListener('click', async function () {
            try {
                var path = '';
                if (window.HexUE && window.HexUE.isDirectBridge()) {
                    var picked = await window.HexUE.pickExportDirectory();
                    if (!picked || picked.cancelled || !picked.path) return;
                    path = await window.HexAPI.call('ExportWorkspaceToDir', picked.path);
                } else if (window.HexAPI.mode() === 'wails') {
                    path = await window.HexAPI.call('ExportWorkspace');
                } else {
                    var dest = await showInputModal('Export Workspace', '', 'Destination folder path (e.g. C:\\Exports)');
                    if (!dest || !dest.trim()) return;
                    path = await window.HexAPI.call('ExportWorkspaceToDir', dest.trim());
                }
                if (path) showToast('Exported to: ' + path, 'success', 6000);
            } catch (e) {
                if (e.message && e.message.indexOf('no folder selected') >= 0) return;
                showToast('Export failed: ' + (e.message || e), 'error');
            }
        });
    }

    // === Tree, Doc CRUD, Search, Save ===

    async function loadTree() {
        try {
            tree = await window.HexAPI.call('GetDocumentTree');
            if (!tree) tree = [];
            renderTree();
            updateEmptyState();
        } catch (e) {
            console.error('loadTree error:', e);
        }
    }

    function renderTree() {
        var pageTree = document.getElementById('page-tree');
        pageTree.innerHTML = '';
        if (!tree || tree.length === 0) return;
        tree.forEach(function (node) {
            if (node.document.isFolder && node.document.title.toLowerCase() === 'assets') return;
            pageTree.appendChild(renderNode(node, 0));
        });
    }

    function renderNode(node, depth) {
        var doc = node.document;
        var el = document.createElement('div');
        el.className = 'tree-item' + (doc.id === currentDocId ? ' selected' : '');
        el.style.paddingLeft = (12 + depth * 18) + 'px';

        var isExpanded = expandedFolders.has(doc.id);
        var hasChildren = node.children && node.children.length > 0;
        var icon = doc.isFolder
            ? '<svg width="16" height="16" viewBox="0 0 16 16" fill="none"><path d="M2 4h4l2 2h6v7H2V4z" stroke="currentColor" stroke-width="1.5" stroke-linejoin="round"/></svg>'
            : '<svg width="16" height="16" viewBox="0 0 16 16" fill="none"><rect x="3" y="2" width="10" height="12" rx="1.5" stroke="currentColor" stroke-width="1.5"/><path d="M5.5 6h5M5.5 8.5h5M5.5 11h3" stroke="currentColor" stroke-width="1" stroke-linecap="round"/></svg>';

        var toggle = doc.isFolder
            ? '<span class="tree-toggle ' + (isExpanded ? 'expanded' : '') + (hasChildren ? '' : ' invisible') + '">\u25B6</span>'
            : '<span class="tree-toggle invisible">\u25B6</span>';

        var statusBadge = '';
        if (!doc.isFolder) {
            if (doc.status === 'draft' && doc.driveFileId) {
                statusBadge = '<span class="tree-badge badge-modified" title="Unpublished changes">Modified</span>';
            } else if (doc.status === 'draft') {
                statusBadge = '<span class="tree-badge badge-draft" title="Draft">Draft</span>';
            }
        }
        el.innerHTML = toggle + '<span class="tree-icon">' + icon + '</span><span class="tree-label">' + escapeHtml(doc.title || 'Untitled') + '</span>' + statusBadge;

        el.addEventListener('click', function (e) {
            e.stopPropagation();
            if (doc.isFolder) { toggleFolder(doc.id); } else { selectDocument(doc.id); }
        });
        el.addEventListener('contextmenu', function (e) {
            e.preventDefault(); e.stopPropagation();
            showContextMenu(e, doc);
        });

        var container = document.createElement('div');
        container.className = 'tree-node';
        container.appendChild(el);

        if (doc.isFolder && isExpanded && node.children) {
            var childDiv = document.createElement('div');
            childDiv.className = 'tree-children';
            node.children.forEach(function (child) { childDiv.appendChild(renderNode(child, depth + 1)); });
            container.appendChild(childDiv);
        }
        return container;
    }

    function toggleFolder(id) {
        if (expandedFolders.has(id)) expandedFolders.delete(id); else expandedFolders.add(id);
        renderTree();
    }

    function expandAncestors(nodes, targetId) {
        for (var i = 0; i < (nodes || []).length; i++) {
            var n = nodes[i];
            if (n.document.id === targetId) return true;
            if (n.children && expandAncestors(n.children, targetId)) {
                expandedFolders.add(n.document.id);
                return true;
            }
        }
        return false;
    }

    async function openDocumentByRef(ref) {
        if (!ref) return;
        try {
            if (!activeWorkspace) {
                var ws = null;
                try { ws = await window.HexAPI.call('GetActiveWorkspace'); } catch (e) { /* ignore */ }
                if (!ws) {
                    var list = await window.HexAPI.call('GetWorkspaces');
                    ws = list && list.length ? list[0] : null;
                }
                if (ws && ws.id) {
                    await openWorkspace(ws.id);
                } else {
                    showToast('Open a workspace first to view this page', 'warning');
                    return;
                }
            }

            var targetId = ref.docId || '';
            if (!targetId && (ref.driveFileId || ref.path)) {
                var resolved = await window.HexAPI.call('ResolveDocument', ref.driveFileId || '', ref.path || '');
                if (resolved && resolved.id) targetId = resolved.id;
            }
            if (!targetId) {
                showToast('Could not locate linked HexNote page', 'warning');
                return;
            }

            if (!findTreeNode(tree, targetId)) {
                await loadTree();
            }
            expandAncestors(tree, targetId);
            renderTree();
            await selectDocument(targetId);
        } catch (e) {
            showToast('Failed to open linked page: ' + (e.message || e), 'error');
        }
    }

    function updateEmptyState() {
        var has = tree && tree.length > 0;
        document.getElementById('empty-state').classList.toggle('hidden', has || !!currentDocId);
        document.getElementById('editor-container').classList.toggle('hidden', !currentDocId);
    }

    async function selectDocument(id) {
        if (currentDocId === id) {
            if (isNarrowDrawerMode()) setSidebarDrawerOpen(false);
            return;
        }
        if (currentDocId) await saveNow();
        currentDocId = id;
        hideDocUpdateBanner();
        try {
            var doc = await window.HexAPI.call('GetDocument', id);
            document.getElementById('editor-container').classList.remove('hidden');
            document.getElementById('empty-state').classList.add('hidden');
            applyDocumentToEditorAtomically(doc);
            renderTree();
            if (isNarrowDrawerMode()) setSidebarDrawerOpen(false);
        } catch (e) {
            console.error('selectDocument error:', e);
        }
    }

    async function createDocument(parentID, isFolder) {
        var title = isFolder ? 'New Folder' : 'New Page';
        try {
            var doc = await window.HexAPI.call('CreateDocument', title, parentID, isFolder);
            if (parentID) expandedFolders.add(parentID);
            await loadTree();
            if (!isFolder) {
                await selectDocument(doc.id);
                document.getElementById('doc-title').select();
            }
        } catch (e) {
            console.error('createDocument error:', e);
            showToast('Error creating document', 'error');
        }
    }

    function findTreeNode(nodes, id) {
        for (var i = 0; i < (nodes || []).length; i++) {
            if (nodes[i].document.id === id) return nodes[i];
            var found = findTreeNode(nodes[i].children, id);
            if (found) return found;
        }
        return null;
    }

    function subtreeHasPublished(node) {
        if (node.document.driveFileId) return true;
        return (node.children || []).some(subtreeHasPublished);
    }

    function deleteWarning(node) {
        var doc = node.document;
        var name = '"' + (doc.title || 'Untitled') + '"';
        var hasChildren = doc.isFolder && node.children && node.children.length > 0;
        var what = doc.isFolder ? 'folder ' + name + (hasChildren ? ' and everything inside it' : '') : name;
        if (subtreeHasPublished(node)) {
            return 'Delete ' + what + ' for everyone?\n\n' +
                "Published pages will be moved to the Google Drive trash, where the folder's owner can restore them for 30 days. " +
                'Collaborators will no longer see them.\n\n' +
                'Edits on this computer that were never published cannot be recovered.';
        }
        return 'Delete ' + what + '?\n\nIt has never been published, so it cannot be recovered.';
    }

    async function deleteDoc(id) {
        var node = findTreeNode(tree, id);
        if (!node) return;
        var ok = await showConfirmModal('Delete', deleteWarning(node), 'Delete', true);
        if (!ok) return;
        try {
            await window.HexAPI.call('DeleteDocument', id);
            if (currentDocId && (currentDocId === id || findTreeNode(node.children, currentDocId))) {
                closeCurrentEditor();
            }
            await loadTree();
            updateEmptyState();
            showToast('Deleted', 'info');
        } catch (e) {
            console.error('deleteDoc error:', e);
            showToast("Couldn't delete: " + (e.message || e), 'error', 8000);
        }
    }

    async function deleteCurrentDoc() {
        if (!currentDocId) return;
        await deleteDoc(currentDocId);
    }

    function onEditorChange() {
        if (!currentDocId || isApplyingExternalUpdate) return;
        window.__hexnoteHasUnsaved = true;
        setSaveStatus('Unsaved');
        var publishBtn = document.getElementById('btn-publish');
        if (publishBtn && publishBtn.style.display === 'none') {
            publishBtn.style.display = '';
            publishBtn.textContent = 'Publish Changes';
        }
        clearTimeout(saveTimeout);
        // Pause auto-save while an external/Drive update banner is awaiting user choice
        if (!pendingExternalUpdate) {
            saveTimeout = setTimeout(saveNow, autoSaveDelay);
        }
    }

    function onTitleChange() {
        if (!currentDocId || isApplyingExternalUpdate) return;
        window.__hexnoteHasUnsaved = true;
        setSaveStatus('Unsaved');
        clearTimeout(saveTimeout);
        if (!pendingExternalUpdate) {
            saveTimeout = setTimeout(saveNow, autoSaveDelay);
        }
    }

    async function saveNow() {
        if (!currentDocId || !editor) return;
        clearTimeout(saveTimeout);
        var title = document.getElementById('doc-title').value.trim() || 'Untitled';
        var content = editor.storage.markdown.getMarkdown();
        if (content.trim() === lastKnownContent.trim() && title === lastKnownTitle) {
            window.__hexnoteHasUnsaved = false;
            setSaveStatus('Saved');
            return;
        }
        setSaveStatus('Saving...');
        try {
            var doc = await window.HexAPI.call('UpdateDocument', currentDocId, title, content);
            lastKnownContent = content;
            lastKnownTitle = title;
            window.__hexnoteHasUnsaved = false;
            setSaveStatus('Saved');
            updatePublishButtonForDoc(doc);
            await loadTree();
        } catch (e) {
            console.error('save error:', e);
            setSaveStatus('Error');
        }
    }

    function setSaveStatus(text) {
        var el = document.getElementById('save-status');
        if (!el) return;
        el.textContent = text;
        var cls = 'save-status';
        if (text === 'Saved') cls += ' saved';
        else if (text === 'Error') cls += ' error';
        else if (text === 'Saving...') cls += ' saving';
        else if (text === 'Unsaved') cls += ' unsaved';
        el.className = cls;
    }

    async function doSearch() {
        var query = document.getElementById('search-input').value.trim();
        var resultsEl = document.getElementById('search-results');
        if (!query) { resultsEl.classList.add('hidden'); return; }
        try {
            var results = await window.HexAPI.call('SearchDocuments', query);
            if (!results || results.length === 0) {
                resultsEl.innerHTML = '<div class="search-empty">No results</div>';
            } else {
                resultsEl.innerHTML = results.map(function (r) {
                    return '<button class="search-result-item" data-id="' + escapeHtml(r.id) + '"><span class="search-result-title">' + escapeHtml(r.title) + '</span><span class="search-result-snippet">' + r.snippet + '</span></button>';
                }).join('');
                resultsEl.querySelectorAll('.search-result-item').forEach(function (item) {
                    item.addEventListener('click', function () {
                        selectDocument(item.dataset.id);
                        document.getElementById('search-input').value = '';
                        resultsEl.classList.add('hidden');
                    });
                });
            }
            resultsEl.classList.remove('hidden');
        } catch (e) { console.error('search error:', e); }
    }

    var contextTarget = null;
    function showContextMenu(e, doc) {
        contextTarget = doc;
        var menu = document.getElementById('context-menu');
        menu.style.top = e.clientY + 'px';
        menu.style.left = e.clientX + 'px';
        menu.classList.remove('hidden');

        var isRoot = !doc;
        menu.querySelector('[data-action="new-page"]').style.display = '';
        menu.querySelector('[data-action="new-folder"]').style.display = '';
        menu.querySelector('[data-action="rename"]').style.display = isRoot ? 'none' : '';
        menu.querySelector('[data-action="delete"]').style.display = isRoot ? 'none' : '';
        menu.querySelector('hr').style.display = isRoot ? 'none' : '';
    }

    async function onContextAction(e) {
        var action = e.target.dataset.action;
        document.getElementById('context-menu').classList.add('hidden');
        var target = contextTarget;
        contextTarget = null;

        var newParentId = '';
        if (target) {
            newParentId = target.isFolder ? target.id : (target.parentId || '');
        }
        switch (action) {
            case 'new-page': await createDocument(newParentId, false); break;
            case 'new-folder': await createDocument(newParentId, true); break;
            case 'rename':
                if (!target) break;
                var newTitle = await showInputModal('Rename', target.title, 'Title');
                if (newTitle && newTitle.trim()) {
                    await window.HexAPI.call('UpdateDocument', target.id, newTitle.trim(), target.content || '');
                    if (currentDocId === target.id) {
                        isApplyingExternalUpdate = true;
                        document.getElementById('doc-title').value = newTitle.trim();
                        lastKnownTitle = newTitle.trim();
                        isApplyingExternalUpdate = false;
                    }
                    await loadTree();
                }
                break;
            case 'delete':
                if (!target) break;
                await deleteDoc(target.id);
                break;
        }
    }

    // === Global Event Binding ===
    function bindGlobalEvents() {
        bindCredentialsEvents();
        bindSigninEvents();
        bindPathChoiceEvents();
        bindWorkspacesEvents();
        bindOnboardingEvents();
        bindJoinEvents();
        bindEditorEvents();
        bindBannerEvents();
        bindConflictModalEvents();
        bindUEJoinModalEvents();
        bindPromptModalEvents();
        bindSharingEvents();
        bindHistoryEvents();
        bindSettingsEvents();

        window.addEventListener('beforeunload', function (e) {
            if (window.__hexnoteHasUnsaved) {
                e.preventDefault();
                e.returnValue = '';
            }
        });
    }

    function escapeHtml(str) {
        var d = document.createElement('div');
        d.textContent = str == null ? '' : String(str);
        return d.innerHTML;
    }
})();
