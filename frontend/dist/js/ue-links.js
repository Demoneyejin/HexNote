// HexNote - Unreal Engine Smart Links, Chips, Hover Popover, Link Health Check,
// Paste Auto-Conversion, Fuzzy Reference Autocomplete, Drop Receiver & Viewport Capture
(function () {
    'use strict';

    var editorRef = null;
    var callbacks = {};
    var ueStatus = { connected: false };
    var statusPollTimer = null;

    // Validation cache: uri -> { uri, valid, redirectUri, suggestion, reason }
    var validationCache = Object.create(null);
    var validateTimer = null;
    var validateSeq = 0;

    // Hover popover state
    var popoverEl = null;
    var popoverAnchor = null;
    var popoverHideTimer = null;
    var popoverShowTimer = null;

    // Autocomplete / Reference picker state
    var pickerEl = null;
    var pickerVisible = false;
    var pickerMode = 'inline'; // 'inline' | 'modal'
    var pickerCategory = 'all'; // 'all' | 'asset' | 'actor' | 'cpp'
    var pickerTriggerRange = null; // { from, to } in ProseMirror doc
    var pickerItems = [];
    var pickerSelectedIndex = 0;
    var pickerSearchTimer = null;
    var pickerSearchSeq = 0;
    var pickerLastQuery = null;

    // Insert Link dialog state
    var linkDialogEl = null;

    var REF_TYPE_META = {
        asset:     { badge: 'ASSET',  label: 'Asset' },
        folder:    { badge: 'FOLDER', label: 'Folder' },
        camera:    { badge: 'CAM',    label: 'Camera' },
        actor:     { badge: 'ACTOR',  label: 'Actor' },
        'bp-node': { badge: 'BP',     label: 'Blueprint Node' },
        cpp:       { badge: 'C++',    label: 'C++ Symbol' },
        datatable: { badge: 'DT',     label: 'DataTable' },
        tag:       { badge: 'TAG',    label: 'Gameplay Tag' },
    };

    function notify(msg, type, duration) {
        if (callbacks && typeof callbacks.onToast === 'function') {
            callbacks.onToast(msg, type || 'info', duration);
        }
    }

    // Also escapes quotes: the popover puts hrefs inside attribute values.
    function escapeHtml(str) {
        return String(str == null ? '' : str)
            .replace(/&/g, '&amp;')
            .replace(/</g, '&lt;')
            .replace(/>/g, '&gt;')
            .replace(/"/g, '&quot;')
            .replace(/'/g, '&#39;');
    }

    // === UE URI Parsing Helpers ===

    function parseUEUri(uri) {
        if (!uri || typeof uri !== 'string' || uri.indexOf('ue://') !== 0) return null;
        var rest = uri.slice(5);
        var qIdx = rest.indexOf('?');
        var pathPart = qIdx === -1 ? rest : rest.slice(0, qIdx);
        var queryStr = qIdx === -1 ? '' : rest.slice(qIdx + 1);
        var slashIdx = pathPart.indexOf('/');
        var refType = slashIdx === -1 ? pathPart : pathPart.slice(0, slashIdx);
        var target = slashIdx === -1 ? '' : pathPart.slice(slashIdx + 1);
        var params = {};
        if (queryStr) {
            var sp = new URLSearchParams(queryStr);
            sp.forEach(function (v, k) { params[k] = v; });
        }
        return {
            uri: uri,
            refType: refType.toLowerCase(),
            target: target,
            params: params,
        };
    }

    function parseHexNoteUri(uri) {
        if (!uri || typeof uri !== 'string' || uri.indexOf('hexnote://') !== 0) return null;
        var rest = uri.slice('hexnote://'.length);
        var qIdx = rest.indexOf('?');
        var queryStr = qIdx === -1 ? '' : rest.slice(qIdx + 1);
        var sp = new URLSearchParams(queryStr);
        return {
            docId: sp.get('docId') || '',
            driveFileId: sp.get('driveFileId') || sp.get('driveId') || '',
            path: sp.get('path') || '',
        };
    }

    function readableLabelFromUri(uri) {
        var parsed = parseUEUri(uri);
        if (!parsed) return uri;
        if (parsed.params.label) return parsed.params.label;
        if (parsed.params.symbol) return parsed.params.symbol;
        if (parsed.params.row) return parsed.target.split('/').pop() + ':' + parsed.params.row;
        if (parsed.params.graph) {
            var bpName = parsed.target.split('/').pop() || 'Blueprint';
            return bpName + ' \u2192 ' + parsed.params.graph;
        }
        if (parsed.refType === 'camera') {
            var mapName = parsed.target.split('/').pop() || 'Viewport';
            return 'Camera: ' + mapName;
        }
        if (parsed.refType === 'tag') return parsed.target;
        var segs = parsed.target.replace(/\/+$/, '').split('/');
        return segs[segs.length - 1] || parsed.target || uri;
    }

    // === Paste Auto-Conversion (UE Copy Reference -> ue:// Markdown links) ===

    // Matches:
    //   /Script/Engine.Blueprint'/Game/Characters/BP_Hero.BP_Hero'
    //   Blueprint'/Game/Characters/BP_Hero.BP_Hero'
    //   /Script/Engine.World'/Game/Maps/L_Main.L_Main'
    var UE_COPY_REF_RE = /^(?:\/Script\/[A-Za-z0-9_]+\.[A-Za-z0-9_]+|[A-Za-z0-9_]+)'(\/[A-Za-z0-9_\/.:-]+)'$/;
    // Matches bare UE package/object paths:
    //   /Game/Maps/L_Main.L_Main  or  /Game/Characters/BP_Hero
    var UE_RAW_PATH_RE = /^\/(Game|Engine|Script)\/[A-Za-z0-9_\/-]+(?:\.[A-Za-z0-9_:-]+)?$/;

    function convertSingleLineToUERef(line) {
        var trimmed = line.trim();
        if (!trimmed) return null;

        // Already a raw ue:// URI
        if (trimmed.indexOf('ue://') === 0 && trimmed.indexOf(' ') === -1) {
            var parsed = parseUEUri(trimmed);
            if (!parsed || !parsed.refType) return null;
            return {
                label: readableLabelFromUri(trimmed),
                uri: trimmed,
                refType: parsed.refType,
            };
        }

        // Standard Unreal "Copy Reference" string
        var m = UE_COPY_REF_RE.exec(trimmed);
        var assetPath = null;
        if (m) {
            assetPath = m[1];
        } else if (UE_RAW_PATH_RE.test(trimmed)) {
            assetPath = trimmed;
        }

        if (!assetPath) return null;
        // Strip trailing `.ObjectName` or `.ObjectName:SubObject`
        var cleanPackage = assetPath.split('.')[0].replace(/^\/+/, '').replace(/\/+$/, '');
        if (!cleanPackage) return null;

        // Determine label from object name or last package segment
        var dotIdx = assetPath.indexOf('.');
        var objName = dotIdx !== -1 ? assetPath.slice(dotIdx + 1).split(':')[0] : '';
        var segments = cleanPackage.split('/');
        var label = objName || segments[segments.length - 1] || cleanPackage;
        // Strip Default__ prefix if present
        label = label.replace(/^Default__/, '');

        return {
            label: label,
            uri: 'ue://asset/' + cleanPackage,
            refType: 'asset',
        };
    }

    function parsePastedUERefs(text) {
        if (!text || typeof text !== 'string') return null;
        var lines = text.split(/\r?\n/).map(function (l) { return l.trim(); }).filter(Boolean);
        if (!lines.length || lines.length > 50) return null;
        var refs = [];
        for (var i = 0; i < lines.length; i++) {
            var ref = convertSingleLineToUERef(lines[i]);
            if (!ref) return null; // Only auto-convert when the entire pasted block is UE refs
            refs.push(ref);
        }
        return refs.length ? refs : null;
    }

    // === Safe ProseMirror Node Insertion ===

    function buildLinkNodes(refs) {
        var nodes = [];
        refs.forEach(function (ref, idx) {
            if (!ref || !ref.uri) return;
            var label = (ref.label && String(ref.label).trim()) || readableLabelFromUri(ref.uri);
            if (idx > 0) {
                nodes.push({ type: 'text', text: ' ' });
            }
            nodes.push({
                type: 'text',
                text: label,
                marks: [{ type: 'link', attrs: { href: ref.uri } }],
            });
        });
        // Add a trailing unlinked space so continued typing exits the link mark cleanly
        if (nodes.length) {
            nodes.push({ type: 'text', text: ' ' });
        }
        return nodes;
    }

    function insertRefs(refsInput, replaceRange) {
        if (!editorRef) {
            notify('Open a page first to insert Unreal references', 'warning');
            return false;
        }
        if (callbacks && typeof callbacks.isDocOpen === 'function' && !callbacks.isDocOpen()) {
            notify('Open or create a page first to insert Unreal references', 'warning');
            return false;
        }

        var list = [];
        if (Array.isArray(refsInput)) {
            list = refsInput;
        } else if (refsInput && Array.isArray(refsInput.refs)) {
            list = refsInput.refs;
        } else if (refsInput && typeof refsInput === 'object' && refsInput.uri) {
            list = [refsInput];
        } else if (typeof refsInput === 'string') {
            var converted = convertSingleLineToUERef(refsInput);
            if (converted) list = [converted];
        }

        var validRefs = list.filter(function (r) { return r && r.uri; });
        if (!validRefs.length) return false;

        var nodes = buildLinkNodes(validRefs);
        var chain = editorRef.chain().focus();
        if (replaceRange && typeof replaceRange.from === 'number' && typeof replaceRange.to === 'number') {
            chain = chain.deleteRange(replaceRange).insertContentAt(replaceRange.from, nodes);
        } else {
            chain = chain.insertContent(nodes);
        }
        chain.run();

        scheduleValidation(250);
        return true;
    }

    // === Link Health Check & Safe DOM Class Sync ===

    function collectDocUEUris() {
        if (!editorRef || !editorRef.state) return [];
        var seen = Object.create(null);
        var uris = [];
        editorRef.state.doc.descendants(function (node) {
            if (!node.marks || !node.marks.length) return;
            for (var i = 0; i < node.marks.length; i++) {
                var m = node.marks[i];
                if (m.type && m.type.name === 'link' && m.attrs && typeof m.attrs.href === 'string') {
                    var href = m.attrs.href;
                    if (href.indexOf('ue://') === 0 && !seen[href]) {
                        seen[href] = true;
                        uris.push(href);
                    }
                }
            }
        });
        return uris;
    }

    // Applies .ue-link-broken / .ue-link-redirect classes safely by pausing ProseMirror's
    // DOMObserver so ProseMirror never treats health decorations as user edits or dirties the doc.
    function applyHealthDecorationsToDOM() {
        if (!editorRef || !editorRef.view || !editorRef.view.dom) return;
        var view = editorRef.view;
        var dom = view.dom;
        var observer = view.domObserver;

        if (observer && typeof observer.stop === 'function') observer.stop();
        try {
            var links = dom.querySelectorAll('a[href^="ue://"]');
            for (var i = 0; i < links.length; i++) {
                var a = links[i];
                var href = a.getAttribute('href') || '';
                var info = validationCache[href];
                a.classList.remove('ue-link-broken', 'ue-link-redirect');
                a.removeAttribute('data-ue-health');
                if (info) {
                    if (info.redirectUri) {
                        a.classList.add('ue-link-redirect');
                        a.setAttribute('data-ue-health', 'redirect');
                    } else if (!info.valid) {
                        a.classList.add('ue-link-broken');
                        a.setAttribute('data-ue-health', 'broken');
                    } else {
                        a.setAttribute('data-ue-health', 'valid');
                    }
                }
            }
        } finally {
            if (observer && typeof observer.start === 'function') observer.start();
        }
    }

    function scheduleHealthDOMSync() {
        requestAnimationFrame(applyHealthDecorationsToDOM);
    }

    async function validateDocumentLinks() {
        if (!editorRef || !window.HexUE) return;
        if (!ueStatus || !ueStatus.connected) {
            applyHealthDecorationsToDOM();
            return;
        }
        var uris = collectDocUEUris();
        if (!uris.length) return;

        var seq = ++validateSeq;
        try {
            var res = await window.HexUE.validateLinks(uris);
            if (seq !== validateSeq) return;
            if (res && res.byUri) {
                Object.keys(res.byUri).forEach(function (u) {
                    validationCache[u] = res.byUri[u];
                });
            }
            applyHealthDecorationsToDOM();
        } catch (e) {
            // Keep UI quiet if UE goes offline mid-check
        }
    }

    function scheduleValidation(delayMs) {
        clearTimeout(validateTimer);
        validateTimer = setTimeout(validateDocumentLinks, delayMs || 400);
    }

    function clearValidationCache() {
        validationCache = Object.create(null);
    }

    // 1-click redirect repair: updates all matching link marks in the current document
    function fixRedirectInEditor(oldUri, newUri) {
        if (!editorRef || !oldUri || !newUri) return false;
        var state = editorRef.state;
        var linkMarkType = state.schema.marks.link;
        if (!linkMarkType) return false;

        var tr = state.tr;
        var changed = false;
        var oldLabel = readableLabelFromUri(oldUri);
        var newLabel = readableLabelFromUri(newUri);

        // Collect spans first so text replacement offsets are applied right-to-left
        var matches = [];
        state.doc.descendants(function (node, pos) {
            if (!node.isText || !node.marks || !node.marks.length) return;
            for (var i = 0; i < node.marks.length; i++) {
                var m = node.marks[i];
                if (m.type === linkMarkType && m.attrs && m.attrs.href === oldUri) {
                    matches.push({
                        from: pos,
                        to: pos + node.nodeSize,
                        text: node.text,
                        attrs: m.attrs,
                        marks: node.marks,
                    });
                    break;
                }
            }
        });

        for (var j = matches.length - 1; j >= 0; j--) {
            var item = matches[j];
            var newAttrs = Object.assign({}, item.attrs, { href: newUri });
            var updatedMarks = item.marks.map(function (m) {
                return m.type === linkMarkType ? linkMarkType.create(newAttrs) : m;
            });
            if (item.text === oldLabel && newLabel && newLabel !== oldLabel) {
                tr.replaceWith(item.from, item.to, state.schema.text(newLabel, updatedMarks));
            } else {
                tr.removeMark(item.from, item.to, linkMarkType);
                tr.addMark(item.from, item.to, linkMarkType.create(newAttrs));
            }
            changed = true;
        }

        if (changed) {
            editorRef.view.dispatch(tr);
            delete validationCache[oldUri];
            validationCache[newUri] = { uri: newUri, valid: true, redirectUri: '', suggestion: '', reason: '' };
            hidePopover();
            scheduleHealthDOMSync();
            notify('Updated redirected link to ' + newLabel, 'success');
        }
        return changed;
    }

    // === Link Navigation & Click Handling ===

    async function handleLinkNavigation(href) {
        if (!href) return;

        if (href.indexOf('ue://') === 0) {
            var res = await window.HexUE.navigate(href);
            if (res && res.ok) {
                notify(res.message || ('Opened ' + readableLabelFromUri(href) + ' in Unreal'), 'success', 2500);
            } else {
                var errMsg = (res && res.error) ? res.error : 'Unreal Engine is not connected';
                notify(errMsg, 'warning', 4500);
            }
            return;
        }

        if (href.indexOf('hexnote://') === 0) {
            var parsed = parseHexNoteUri(href);
            if (parsed && callbacks && typeof callbacks.onOpenHexNoteLink === 'function') {
                callbacks.onOpenHexNoteLink(parsed);
            }
            return;
        }

        if (/^(https?:\/\/|mailto:)/i.test(href)) {
            window.HexAPI.openExternalURL(href);
        }
    }

    // === Hover Popover for ue:// Links ===

    function ensurePopover() {
        if (popoverEl) return popoverEl;
        popoverEl = document.createElement('div');
        popoverEl.id = 'ue-link-popover';
        popoverEl.className = 'ue-link-popover hidden';
        popoverEl.addEventListener('mouseenter', function () {
            clearTimeout(popoverHideTimer);
        });
        popoverEl.addEventListener('mouseleave', function () {
            scheduleHidePopover(180);
        });
        document.body.appendChild(popoverEl);
        return popoverEl;
    }

    function scheduleHidePopover(delayMs) {
        clearTimeout(popoverShowTimer);
        clearTimeout(popoverHideTimer);
        popoverHideTimer = setTimeout(hidePopover, delayMs || 160);
    }

    function hidePopover() {
        clearTimeout(popoverShowTimer);
        clearTimeout(popoverHideTimer);
        popoverAnchor = null;
        if (popoverEl) popoverEl.classList.add('hidden');
    }

    function buildRevealUri(parsed) {
        if (!parsed) return '';
        var basePath = parsed.target.replace(/^\/+/, '');
        if (parsed.refType === 'asset' || parsed.refType === 'bp-node' || parsed.refType === 'datatable') {
            return 'ue://asset/' + basePath + '?action=reveal';
        }
        return '';
    }

    function copyTextToClipboard(text) {
        if (navigator.clipboard && typeof navigator.clipboard.writeText === 'function') {
            return navigator.clipboard.writeText(text).catch(function () { fallbackCopy(text); });
        }
        fallbackCopy(text);
        return Promise.resolve();
    }

    function fallbackCopy(text) {
        var ta = document.createElement('textarea');
        ta.value = text;
        ta.style.position = 'fixed';
        ta.style.left = '-9999px';
        document.body.appendChild(ta);
        ta.select();
        try { document.execCommand('copy'); } catch (e) { /* ignore */ }
        document.body.removeChild(ta);
    }

    function showPopoverForAnchor(anchor) {
        if (!anchor) return;
        var href = anchor.getAttribute('href') || '';
        var parsed = parseUEUri(href);
        if (!parsed) return;

        popoverAnchor = anchor;
        var pop = ensurePopover();
        var meta = REF_TYPE_META[parsed.refType] || { badge: parsed.refType.toUpperCase(), label: parsed.refType };
        var health = validationCache[href] || null;
        var revealUri = buildRevealUri(parsed);

        var healthHtml = '';
        if (health && health.redirectUri) {
            healthHtml = '<div class="ue-pop-health ue-pop-health-redirect">Redirected \u2192 <code>' + escapeHtml(health.redirectUri) + '</code></div>';
        } else if (health && !health.valid) {
            var detail = health.reason || 'Target not found in Unreal project';
            if (health.suggestion) detail += ' (Did you mean ' + health.suggestion + '?)';
            healthHtml = '<div class="ue-pop-health ue-pop-health-broken">' + escapeHtml(detail) + '</div>';
        }

        var thumbUrl = '';
        if (ueStatus && ueStatus.connected && (parsed.refType === 'asset' || parsed.refType === 'bp-node' || parsed.refType === 'datatable')) {
            thumbUrl = window.HexUE.getThumbnailUrl(href);
        }

        var thumbHtml = thumbUrl
            ? '<div class="ue-pop-thumb-wrap"><img class="ue-pop-thumb" src="' + escapeHtml(thumbUrl) + '" alt=""></div>'
            : '';

        var actionsHtml =
            '<button class="ue-pop-btn ue-pop-btn-primary" data-pop-action="open">Open</button>' +
            (revealUri ? '<button class="ue-pop-btn" data-pop-action="reveal">Reveal</button>' : '') +
            '<button class="ue-pop-btn" data-pop-action="copy">Copy URI</button>' +
            (health && health.redirectUri ? '<button class="ue-pop-btn ue-pop-btn-warn" data-pop-action="fix-redirect">Fix Redirect</button>' : '');

        pop.innerHTML =
            '<div class="ue-pop-top">' +
                thumbHtml +
                '<div class="ue-pop-info">' +
                    '<div class="ue-pop-title-row">' +
                        '<span class="ue-pop-badge ue-type-' + escapeHtml(parsed.refType) + '">' + escapeHtml(meta.badge) + '</span>' +
                        '<span class="ue-pop-label">' + escapeHtml(anchor.textContent || readableLabelFromUri(href)) + '</span>' +
                    '</div>' +
                    '<div class="ue-pop-uri" title="' + escapeHtml(href) + '">' + escapeHtml(href) + '</div>' +
                '</div>' +
            '</div>' +
            healthHtml +
            '<div class="ue-pop-actions">' + actionsHtml + '</div>';

        var img = pop.querySelector('.ue-pop-thumb');
        if (img) {
            img.addEventListener('error', function () {
                var wrap = img.closest('.ue-pop-thumb-wrap');
                if (wrap) wrap.style.display = 'none';
            });
        }

        pop.querySelectorAll('[data-pop-action]').forEach(function (btn) {
            btn.addEventListener('click', function (e) {
                e.preventDefault();
                e.stopPropagation();
                var act = btn.dataset.popAction;
                if (act === 'open') {
                    hidePopover();
                    handleLinkNavigation(href);
                } else if (act === 'reveal' && revealUri) {
                    hidePopover();
                    handleLinkNavigation(revealUri);
                } else if (act === 'copy') {
                    copyTextToClipboard(href);
                    notify('Copied URI', 'info', 1800);
                    hidePopover();
                } else if (act === 'fix-redirect' && health && health.redirectUri) {
                    fixRedirectInEditor(href, health.redirectUri);
                }
            });
        });

        pop.classList.remove('hidden');
        positionFloatingBox(pop, anchor.getBoundingClientRect());
    }

    function positionFloatingBox(box, rect) {
        var margin = 8;
        var boxW = box.offsetWidth || 300;
        var boxH = box.offsetHeight || 120;
        var left = rect.left;
        if (left + boxW > window.innerWidth - margin) {
            left = Math.max(margin, window.innerWidth - boxW - margin);
        }
        var top = rect.bottom + 6;
        if (top + boxH > window.innerHeight - margin) {
            top = Math.max(margin, rect.top - boxH - 6);
        }
        box.style.left = Math.round(left) + 'px';
        box.style.top = Math.round(top) + 'px';
    }

    // === Fuzzy UE Reference Autocomplete & Manual Picker ===

    function ensurePicker() {
        if (pickerEl) return pickerEl;
        pickerEl = document.createElement('div');
        pickerEl.id = 'ue-ref-picker';
        pickerEl.className = 'ue-ref-picker hidden';
        pickerEl.innerHTML =
            '<div class="ue-picker-header">' +
                '<input type="text" id="ue-picker-search" class="ue-picker-input" placeholder="Search Unreal assets, actors, C++..." autocomplete="off">' +
                '<div class="ue-picker-tabs">' +
                    '<button class="ue-picker-tab active" data-cat="all">All</button>' +
                    '<button class="ue-picker-tab" data-cat="asset">Assets</button>' +
                    '<button class="ue-picker-tab" data-cat="actor">Actors</button>' +
                    '<button class="ue-picker-tab" data-cat="cpp">C++</button>' +
                '</div>' +
            '</div>' +
            '<div id="ue-picker-list" class="ue-picker-list"></div>' +
            '<div class="ue-picker-footer">' +
                '<span id="ue-picker-hint">Up/Down to navigate \u00B7 Enter to insert \u00B7 Esc to close</span>' +
            '</div>';

        var input = pickerEl.querySelector('#ue-picker-search');
        input.addEventListener('input', function () {
            schedulePickerSearch(input.value.trim());
        });
        input.addEventListener('keydown', function (e) {
            if (handlePickerKey(e)) {
                e.preventDefault();
                e.stopPropagation();
            }
        });

        pickerEl.querySelectorAll('.ue-picker-tab').forEach(function (tab) {
            tab.addEventListener('mousedown', function (e) { e.preventDefault(); });
            tab.addEventListener('click', function () {
                pickerCategory = tab.dataset.cat;
                pickerEl.querySelectorAll('.ue-picker-tab').forEach(function (t) {
                    t.classList.toggle('active', t === tab);
                });
                schedulePickerSearch(getCurrentPickerQuery(), 0);
            });
        });

        document.addEventListener('mousedown', function (e) {
            if (!pickerVisible) return;
            if (pickerEl.contains(e.target)) return;
            if (pickerMode === 'inline' && editorRef && editorRef.view.dom.contains(e.target)) return;
            closePicker();
        });

        document.body.appendChild(pickerEl);
        return pickerEl;
    }

    function getCurrentPickerQuery() {
        if (pickerMode === 'modal') {
            var input = pickerEl && pickerEl.querySelector('#ue-picker-search');
            return input ? input.value.trim() : '';
        }
        return pickerLastQuery || '';
    }

    function detectInlineTrigger() {
        if (!editorRef || !editorRef.state) return null;
        var sel = editorRef.state.selection;
        if (!sel.empty) return null;
        var $from = sel.$from;
        // Skip code blocks
        if ($from.parent && $from.parent.type && $from.parent.type.name === 'codeBlock') return null;

        var textBefore = $from.parent.textBetween(0, $from.parentOffset, '\uFFFC', '\uFFFC');
        // Match `[[query` or `@ue:query` at end of textBefore (no newlines or closing `]]`)
        var m = /(?:^|[\s(])(\[\[|@ue:)([^\[\]\r\n]{0,60})$/.exec(textBefore);
        if (!m) return null;

        var triggerLen = m[1].length + m[2].length;
        var from = sel.from - triggerLen;
        return {
            from: from,
            to: sel.from,
            query: m[2].trim(),
        };
    }

    function openPicker(opts) {
        opts = opts || {};
        var box = ensurePicker();
        pickerMode = opts.mode || 'modal';
        pickerTriggerRange = opts.range || null;
        pickerCategory = opts.category || 'all';
        pickerSelectedIndex = 0;
        pickerVisible = true;

        var searchInput = box.querySelector('#ue-picker-search');
        box.classList.toggle('ue-picker-inline', pickerMode === 'inline');
        box.querySelectorAll('.ue-picker-tab').forEach(function (t) {
            t.classList.toggle('active', t.dataset.cat === pickerCategory);
        });

        box.classList.remove('hidden');

        if (opts.anchorRect) {
            positionFloatingBox(box, opts.anchorRect);
        } else if (editorRef && editorRef.view) {
            try {
                var coords = editorRef.view.coordsAtPos(editorRef.state.selection.from);
                positionFloatingBox(box, { left: coords.left, top: coords.top, bottom: coords.bottom, right: coords.right });
            } catch (e) {
                box.style.left = Math.max(16, Math.round((window.innerWidth - 360) / 2)) + 'px';
                box.style.top = '110px';
            }
        }

        var initialQuery = opts.query != null ? opts.query : '';
        pickerLastQuery = initialQuery;
        if (pickerMode === 'modal') {
            searchInput.value = initialQuery;
            searchInput.focus();
            searchInput.select();
        }
        schedulePickerSearch(initialQuery, 0);
    }

    function closePicker() {
        pickerVisible = false;
        pickerTriggerRange = null;
        pickerLastQuery = null;
        clearTimeout(pickerSearchTimer);
        if (pickerEl) pickerEl.classList.add('hidden');
    }

    function schedulePickerSearch(query, delayMs) {
        clearTimeout(pickerSearchTimer);
        var wait = typeof delayMs === 'number' ? delayMs : 150;
        pickerSearchTimer = setTimeout(function () {
            runPickerSearch(query);
        }, wait);
    }

    async function runPickerSearch(query) {
        var listEl = pickerEl && pickerEl.querySelector('#ue-picker-list');
        if (!listEl) return;

        if (!ueStatus || !ueStatus.connected) {
            // Re-check status once in case UE just booted
            var fresh = await window.HexUE.getStatus();
            updateStatusInternal(fresh);
            if (!fresh || !fresh.connected) {
                pickerItems = [];
                listEl.innerHTML = '<div class="ue-picker-empty">Unreal Engine is not connected. Open your UE project with the HexNote plugin enabled to search live assets, actors, and C++.</div>';
                return;
            }
        }

        var seq = ++pickerSearchSeq;
        listEl.innerHTML = '<div class="ue-picker-empty">Searching Unreal Engine...</div>';

        var limit = pickerCategory === 'all' ? 8 : 20;
        var promises = [];
        if (pickerCategory === 'all' || pickerCategory === 'asset') {
            promises.push(window.HexUE.searchAssets(query, '', limit));
        }
        if (pickerCategory === 'all' || pickerCategory === 'actor') {
            promises.push(window.HexUE.searchActors(query, '', limit));
        }
        if (pickerCategory === 'all' || pickerCategory === 'cpp') {
            promises.push(window.HexUE.searchCpp(query, '', limit));
        }

        var chunks = await Promise.all(promises);
        if (seq !== pickerSearchSeq || !pickerVisible) return;

        var combined = [];
        chunks.forEach(function (arr) {
            if (Array.isArray(arr)) combined = combined.concat(arr);
        });

        pickerItems = combined;
        pickerSelectedIndex = 0;
        renderPickerList();
    }

    function renderPickerList() {
        var listEl = pickerEl && pickerEl.querySelector('#ue-picker-list');
        if (!listEl) return;

        if (!pickerItems.length) {
            listEl.innerHTML = '<div class="ue-picker-empty">No matching Unreal references found.</div>';
            return;
        }

        listEl.innerHTML = pickerItems.map(function (item, idx) {
            var meta = REF_TYPE_META[item.refType] || { badge: (item.refType || 'UE').toUpperCase() };
            var sub = '';
            if (item.refType === 'asset') sub = (item.className ? item.className + ' \u00B7 ' : '') + (item.path || '');
            else if (item.refType === 'actor') sub = (item.className ? item.className + ' \u00B7 ' : '') + (item.mapPath || '');
            else if (item.refType === 'cpp') sub = (item.file || '') + (item.line ? ':' + item.line : '');

            return '<button type="button" class="ue-picker-item' + (idx === pickerSelectedIndex ? ' selected' : '') + '" data-idx="' + idx + '">' +
                '<span class="ue-pop-badge ue-type-' + escapeHtml(item.refType || 'asset') + '">' + escapeHtml(meta.badge) + '</span>' +
                '<span class="ue-picker-item-text">' +
                    '<span class="ue-picker-item-name">' + escapeHtml(item.label || item.name) + '</span>' +
                    '<span class="ue-picker-item-sub">' + escapeHtml(sub) + '</span>' +
                '</span>' +
            '</button>';
        }).join('');

        listEl.querySelectorAll('.ue-picker-item').forEach(function (btn) {
            btn.addEventListener('mousedown', function (e) { e.preventDefault(); });
            btn.addEventListener('click', function () {
                var idx = parseInt(btn.dataset.idx, 10);
                selectPickerItem(idx);
            });
            btn.addEventListener('mouseenter', function () {
                var idx = parseInt(btn.dataset.idx, 10);
                if (!isNaN(idx)) {
                    pickerSelectedIndex = idx;
                    updatePickerSelectionHighlight();
                }
            });
        });
    }

    function updatePickerSelectionHighlight() {
        if (!pickerEl) return;
        var items = pickerEl.querySelectorAll('.ue-picker-item');
        items.forEach(function (el, idx) {
            var active = idx === pickerSelectedIndex;
            el.classList.toggle('selected', active);
            if (active && el.scrollIntoView) {
                el.scrollIntoView({ block: 'nearest' });
            }
        });
    }

    function selectPickerItem(idx) {
        var item = pickerItems[idx];
        if (!item || !item.uri) return;
        var range = pickerMode === 'inline' ? pickerTriggerRange : null;
        closePicker();
        insertRefs([{ label: item.label || item.name, uri: item.uri, refType: item.refType }], range);
    }

    function handlePickerKey(event) {
        if (!pickerVisible) return false;
        if (event.key === 'Escape') {
            closePicker();
            if (editorRef) editorRef.commands.focus();
            return true;
        }
        if (event.key === 'ArrowDown') {
            if (pickerItems.length) {
                pickerSelectedIndex = (pickerSelectedIndex + 1) % pickerItems.length;
                updatePickerSelectionHighlight();
            }
            return true;
        }
        if (event.key === 'ArrowUp') {
            if (pickerItems.length) {
                pickerSelectedIndex = (pickerSelectedIndex - 1 + pickerItems.length) % pickerItems.length;
                updatePickerSelectionHighlight();
            }
            return true;
        }
        if (event.key === 'Enter' || event.key === 'Tab') {
            if (pickerItems.length && pickerItems[pickerSelectedIndex]) {
                selectPickerItem(pickerSelectedIndex);
                return true;
            }
            if (event.key === 'Enter' && pickerMode === 'inline') {
                closePicker();
                return false;
            }
        }
        return false;
    }

    function syncInlineAutocomplete() {
        if (!editorRef) return;
        if (pickerVisible && pickerMode === 'modal') return;
        var trig = detectInlineTrigger();
        if (!trig) {
            if (pickerVisible && pickerMode === 'inline') closePicker();
            return;
        }
        if (!pickerVisible) {
            var anchorRect = null;
            try {
                var c = editorRef.view.coordsAtPos(trig.to);
                anchorRect = { left: c.left, top: c.top, bottom: c.bottom, right: c.right };
            } catch (e) { /* ignore */ }
            openPicker({ mode: 'inline', range: { from: trig.from, to: trig.to }, query: trig.query, anchorRect: anchorRect });
        } else {
            pickerTriggerRange = { from: trig.from, to: trig.to };
            if (trig.query !== pickerLastQuery) {
                pickerLastQuery = trig.query;
                schedulePickerSearch(trig.query);
            }
        }
    }

    // === Insert Link Dialog (CEF-safe DOM modal, never relies on window.prompt) ===

    function ensureLinkDialog() {
        if (linkDialogEl) return linkDialogEl;
        linkDialogEl = document.createElement('div');
        linkDialogEl.id = 'hex-link-modal';
        linkDialogEl.className = 'modal-overlay hidden';
        linkDialogEl.innerHTML =
            '<div class="modal-content modal-compact">' +
                '<div class="modal-header">' +
                    '<h3>Insert Link</h3>' +
                    '<button type="button" id="btn-close-link-modal" class="btn-icon">&times;</button>' +
                '</div>' +
                '<div class="settings-form">' +
                    '<div class="settings-group">' +
                        '<label for="hex-link-url">URL (https://, ue://, hexnote://)</label>' +
                        '<input type="text" id="hex-link-url" class="input-text" placeholder="https://... or ue://asset/Game/..." autocomplete="off">' +
                    '</div>' +
                    '<div class="settings-group">' +
                        '<label for="hex-link-label">Label (optional)</label>' +
                        '<input type="text" id="hex-link-label" class="input-text" placeholder="Display text" autocomplete="off">' +
                    '</div>' +
                    '<div class="settings-actions modal-actions-row">' +
                        '<button type="button" id="btn-remove-link" class="btn-secondary hidden">Remove Link</button>' +
                        '<button type="button" id="btn-cancel-link" class="btn-secondary">Cancel</button>' +
                        '<button type="button" id="btn-apply-link" class="btn-primary">Apply</button>' +
                    '</div>' +
                '</div>' +
            '</div>';

        document.body.appendChild(linkDialogEl);

        function closeDialog() {
            linkDialogEl.classList.add('hidden');
            if (editorRef) editorRef.commands.focus();
        }

        function applyDialog() {
            if (!editorRef) { closeDialog(); return; }
            var url = linkDialogEl.querySelector('#hex-link-url').value.trim();
            var label = linkDialogEl.querySelector('#hex-link-label').value.trim();
            if (!url) {
                editorRef.chain().focus().extendMarkRange('link').unsetLink().run();
                closeDialog();
                return;
            }
            var sel = editorRef.state.selection;
            var editingExistingLink = sel.empty && editorRef.isActive('link');
            // Allow pasting raw UE Copy Reference strings directly into the URL input
            var converted = convertSingleLineToUERef(url);
            if (converted) {
                url = converted.uri;
                if (!label && !editingExistingLink) label = converted.label;
            } else {
                url = normalizeLinkUrl(url);
                if (!url) {
                    notify('Enter a web address such as https://example.com, or a ue:// or hexnote:// link', 'warning');
                    return;
                }
            }
            if (editingExistingLink) {
                if (label) {
                    editorRef.chain().focus().extendMarkRange('link').deleteSelection().insertContent([
                        { type: 'text', text: label, marks: [{ type: 'link', attrs: { href: url } }] },
                    ]).run();
                } else {
                    editorRef.chain().focus().extendMarkRange('link').setLink({ href: url }).run();
                }
            } else if (sel.empty) {
                var text = label || (url.indexOf('ue://') === 0 ? readableLabelFromUri(url) : url);
                editorRef.chain().focus().insertContent([
                    { type: 'text', text: text, marks: [{ type: 'link', attrs: { href: url } }] },
                    { type: 'text', text: ' ' },
                ]).run();
            } else if (label) {
                editorRef.chain().focus().deleteSelection().insertContent([
                    { type: 'text', text: label, marks: [{ type: 'link', attrs: { href: url } }] },
                ]).run();
            } else {
                editorRef.chain().focus().extendMarkRange('link').setLink({ href: url }).run();
            }
            closeDialog();
            if (url.indexOf('ue://') === 0) scheduleValidation(250);
        }

        linkDialogEl.querySelector('#btn-close-link-modal').addEventListener('click', closeDialog);
        linkDialogEl.querySelector('#btn-cancel-link').addEventListener('click', closeDialog);
        linkDialogEl.querySelector('#btn-apply-link').addEventListener('click', applyDialog);
        linkDialogEl.querySelector('#btn-remove-link').addEventListener('click', function () {
            if (editorRef) editorRef.chain().focus().extendMarkRange('link').unsetLink().run();
            closeDialog();
        });
        linkDialogEl.addEventListener('keydown', function (e) {
            if (e.key === 'Escape') { e.preventDefault(); closeDialog(); }
            if (e.key === 'Enter') { e.preventDefault(); applyDialog(); }
        });

        return linkDialogEl;
    }

    // normalizeLinkUrl accepts HexNote's smart links (ue://, hexnote://) and
    // web or mail links; a bare domain gets https://. Anything else
    // (javascript:, data:, file:...) returns ''.
    function normalizeLinkUrl(raw) {
        var url = (raw || '').trim();
        if (!url) return '';
        if (/^(ue|hexnote):\/\/\S+$/i.test(url)) return url;
        if (/^mailto:\S+$/i.test(url)) return url;
        if (!/^[a-z][a-z0-9+.-]*:/i.test(url)) url = 'https://' + url.replace(/^\/+/, '');
        return /^https?:\/\/[^\s]+$/i.test(url) ? url : '';
    }

    function openInsertLinkDialog() {
        if (!editorRef) return;
        var dlg = ensureLinkDialog();
        var attrs = editorRef.getAttributes('link') || {};
        var sel = editorRef.state.selection;
        var selectedText = sel.empty ? '' : editorRef.state.doc.textBetween(sel.from, sel.to, ' ');

        var urlInput = dlg.querySelector('#hex-link-url');
        var labelInput = dlg.querySelector('#hex-link-label');
        var removeBtn = dlg.querySelector('#btn-remove-link');

        urlInput.value = attrs.href || '';
        labelInput.value = selectedText || '';
        removeBtn.classList.toggle('hidden', !attrs.href);
        dlg.classList.remove('hidden');
        urlInput.focus();
        urlInput.select();
    }

    // === Capture Unreal Viewport ===

    async function captureAndInsertViewport() {
        if (!editorRef) {
            notify('Open a page first to insert a viewport capture', 'warning');
            return;
        }
        if (callbacks && typeof callbacks.isDocOpen === 'function' && !callbacks.isDocOpen()) {
            notify('Open or create a page first to insert a viewport capture', 'warning');
            return;
        }

        notify('Capturing Unreal viewport...', 'info', 2000);
        try {
            var cap = await window.HexUE.captureViewport();
            if (!cap || !cap.ok || !cap.imageBase64) {
                notify((cap && cap.error) || 'Could not capture Unreal viewport (is UE open?)', 'error', 4500);
                return;
            }
            var filename = cap.filename || ('ue_viewport_' + Date.now() + '.png');
            var imgUrl = await window.HexAPI.call('UploadImage', cap.imageBase64, filename);
            imgUrl = String(imgUrl || '').replace(/^\/+/, '/');
            if (!imgUrl) {
                notify('Failed to store captured viewport image', 'error');
                return;
            }

            var mapName = cap.mapPath ? cap.mapPath.split('/').pop() : 'UE Viewport';
            var nodes = [
                { type: 'image', attrs: { src: imgUrl, alt: 'Viewport - ' + mapName } },
            ];
            if (cap.cameraUri) {
                nodes.push({
                    type: 'paragraph',
                    content: [
                        {
                            type: 'text',
                            text: 'Camera: ' + mapName,
                            marks: [{ type: 'link', attrs: { href: cap.cameraUri } }],
                        },
                    ],
                });
            }

            var at = editorRef.state.selection.to;
            var docSize = editorRef.state.doc.content.size;
            at = Math.max(0, Math.min(at, docSize));
            editorRef.chain().focus().insertContentAt(at, nodes).run();
            notify('Inserted Unreal viewport snapshot', 'success', 2500);
            if (cap.cameraUri) scheduleValidation(300);
        } catch (e) {
            notify('Viewport capture failed: ' + (e.message || e), 'error', 4500);
        }
    }

    // === UE Connection Status Polling ===

    function updateStatusInternal(nextStatus) {
        var wasConnected = !!(ueStatus && ueStatus.connected);
        ueStatus = nextStatus && nextStatus.connected ? nextStatus : { connected: false };
        var isConnected = !!ueStatus.connected;

        // Update UI indicator element if present
        var dot = document.getElementById('ue-status-dot');
        var text = document.getElementById('ue-status-text');
        var badge = document.getElementById('ue-status-badge');
        if (dot) dot.classList.toggle('connected', isConnected);
        if (text) {
            text.textContent = isConnected
                ? ('UE: ' + (ueStatus.projectName || 'Connected'))
                : 'UE Offline';
        }
        if (badge) {
            badge.classList.toggle('connected', isConnected);
            badge.title = isConnected
                ? ('Connected to ' + (ueStatus.projectName || 'Unreal Engine') +
                    (ueStatus.engineVersion ? ' (UE ' + ueStatus.engineVersion + ')' : '') +
                    (ueStatus.activeMap ? '\nMap: ' + ueStatus.activeMap : ''))
                : 'Unreal Engine Editor not detected';
        }

        if (callbacks && typeof callbacks.onStatusChange === 'function') {
            callbacks.onStatusChange(ueStatus);
        }

        if (!wasConnected && isConnected) {
            scheduleValidation(200);
        }
    }

    async function refreshUEStatus() {
        if (!window.HexUE) return { connected: false };
        var status = await window.HexUE.getStatus();
        updateStatusInternal(status);
        return status;
    }

    function startStatusPolling() {
        if (statusPollTimer) return;
        refreshUEStatus();
        statusPollTimer = setInterval(refreshUEStatus, 10000);
        window.addEventListener('focus', function () { refreshUEStatus(); });
    }

    // === Attach to TipTap Editor ===

    function attach(editor, opts) {
        editorRef = editor;
        callbacks = opts || {};

        var existingClick = editor.view.props.handleClick;
        var existingPaste = editor.view.props.handlePaste;
        var existingKeyDown = editor.view.props.handleKeyDown;

        editor.view.setProps({
            handleKeyDown: function (view, event) {
                if (pickerVisible && handlePickerKey(event)) return true;
                if (existingKeyDown && existingKeyDown(view, event)) return true;
                return false;
            },
            handleClick: function (view, pos, event) {
                if (event.button === 0 && !event.altKey) {
                    var target = event.target;
                    var anchor = target && target.closest ? target.closest('a[href]') : null;
                    if (anchor && view.dom.contains(anchor)) {
                        var href = anchor.getAttribute('href') || '';
                        // Smart links (ue://, hexnote://) navigate on a plain click.
                        // In the desktop app, web links open with Ctrl/Cmd+click so
                        // a plain click can place the cursor and edit the link text.
                        // Inside the Unreal editor pane a plain click opens them
                        // too (HexNoteUE's behavior there), since the pane is used
                        // mostly for reading notes next to the level.
                        var isSmart = href.indexOf('ue://') === 0 || href.indexOf('hexnote://') === 0;
                        var isWeb = /^(https?:\/\/|mailto:)/i.test(href);
                        var embeddedUE = !!(window.HexAPI && window.HexAPI.isEmbeddedUE && window.HexAPI.isEmbeddedUE());
                        if (isSmart || (isWeb && (embeddedUE || event.ctrlKey || event.metaKey))) {
                            event.preventDefault();
                            hidePopover();
                            handleLinkNavigation(href);
                            return true;
                        }
                    }
                }
                if (existingClick && existingClick(view, pos, event)) return true;
                return false;
            },
            handlePaste: function (view, event, slice) {
                if (existingPaste && existingPaste(view, event, slice)) return true;
                var text = event.clipboardData && event.clipboardData.getData('text/plain');
                if (!text) return false;
                var refs = parsePastedUERefs(text);
                if (!refs || !refs.length) return false;
                event.preventDefault();
                insertRefs(refs);
                notify('Converted ' + refs.length + ' Unreal reference' + (refs.length > 1 ? 's' : ''), 'info', 2000);
                return true;
            },
        });

        // Hover popover listeners on ProseMirror root
        var dom = editor.view.dom;
        dom.addEventListener('mouseover', function (e) {
            var anchor = e.target && e.target.closest ? e.target.closest('a[href^="ue://"]') : null;
            if (!anchor || !dom.contains(anchor)) return;
            if (anchor === popoverAnchor && popoverEl && !popoverEl.classList.contains('hidden')) {
                clearTimeout(popoverHideTimer);
                return;
            }
            clearTimeout(popoverHideTimer);
            clearTimeout(popoverShowTimer);
            popoverShowTimer = setTimeout(function () {
                showPopoverForAnchor(anchor);
            }, 140);
        });

        dom.addEventListener('mouseout', function (e) {
            var anchor = e.target && e.target.closest ? e.target.closest('a[href^="ue://"]') : null;
            if (!anchor) return;
            var related = e.relatedTarget;
            if (related && (anchor.contains(related) || (popoverEl && popoverEl.contains(related)))) return;
            scheduleHidePopover(180);
        });

        // Keep health classes synced after ProseMirror transactions without dirtying doc
        editor.on('transaction', function () {
            scheduleHealthDOMSync();
        });

        // Trigger inline [[ / @ue: autocomplete
        editor.on('update', function () {
            syncInlineAutocomplete();
        });
        editor.on('selectionUpdate', function () {
            syncInlineAutocomplete();
        });

        startStatusPolling();
    }

    window.HexUELinks = {
        attach: attach,
        insertRefs: insertRefs,
        openPicker: function () { openPicker({ mode: 'modal' }); },
        closePicker: closePicker,
        openInsertLinkDialog: openInsertLinkDialog,
        captureAndInsertViewport: captureAndInsertViewport,
        validateDocumentLinks: validateDocumentLinks,
        clearValidationCache: clearValidationCache,
        refreshUEStatus: refreshUEStatus,
        getUEStatus: function () { return ueStatus; },
        parseUEUri: parseUEUri,
        parseHexNoteUri: parseHexNoteUri,
        convertSingleLineToUERef: convertSingleLineToUERef,
    };
})();
