// HexNote - Dual-Host Transport (Wails WebView2 + Local HTTP/WS Daemon)
// and Unreal Engine Bridge (direct SWebBrowser BindUObject + Daemon Proxy)
(function () {
    'use strict';

    // === Query Params & Auth Token Persistence ===
    var params = new URLSearchParams(window.location.search || '');

    function safeSessionGet(key) {
        try { return window.sessionStorage ? window.sessionStorage.getItem(key) : null; } catch (e) { return null; }
    }
    function safeSessionSet(key, val) {
        try { if (window.sessionStorage) window.sessionStorage.setItem(key, val); } catch (e) { /* ignore */ }
    }

    var urlToken = params.get('token') || '';
    if (urlToken) {
        safeSessionSet('hexnote_auth_token', urlToken);
    }
    var authToken = urlToken || safeSessionGet('hexnote_auth_token') || '';

    var urlEmbed = params.get('embed') || '';
    if (urlEmbed === 'ue') {
        safeSessionSet('hexnote_embed', 'ue');
    }
    var startupDriveFolderId = params.get('driveFolderId') || '';
    var startupDocParams = {
        docId: params.get('docId') || '',
        driveFileId: params.get('driveFileId') || '',
        path: params.get('path') || '',
    };

    // === Host Mode State ===
    var detectedMode = null; // 'wails' | 'http'
    var readyPromise = null;
    var localServerInfo = null; // { port, token, pid, version } discovered in Wails mode via GetServerInfo()
    var localServerInfoPromise = null;

    // Event listener registry: eventName -> Array<Function>
    var eventListeners = Object.create(null);
    var wailsBridgedEvents = Object.create(null);

    // WebSocket state (HTTP mode)
    var ws = null;
    var wsStatus = 'disconnected';
    var wsReconnectDelay = 500;
    var wsReconnectTimer = null;
    var wsShouldReconnect = false;

    function hasWailsApp() {
        return !!(window.go && window.go.main && window.go.main.App);
    }

    function hasUEBridge() {
        return !!(window.ue && window.ue.hexnote);
    }

    function isLikelyHttpDaemon() {
        var host = window.location.hostname || '';
        var proto = window.location.protocol || '';
        if (urlToken || urlEmbed === 'ue' || hasUEBridge()) return true;
        if ((proto === 'http:' || proto === 'https:') && (host === '127.0.0.1' || host === 'localhost')) {
            return true;
        }
        return false;
    }

    function emitLocal(eventName, data) {
        var list = eventListeners[eventName];
        if (list && list.length) {
            list.slice().forEach(function (fn) {
                try { fn(data); } catch (err) { console.error('[HexAPI] event listener error for ' + eventName + ':', err); }
            });
        }
        var wild = eventListeners['*'];
        if (wild && wild.length) {
            wild.slice().forEach(function (fn) {
                try { fn(eventName, data); } catch (err) { console.error('[HexAPI] wildcard listener error:', err); }
            });
        }
    }

    function bridgeWailsEvent(eventName) {
        if (detectedMode !== 'wails') return;
        if (wailsBridgedEvents[eventName]) return;
        if (!window.runtime || typeof window.runtime.EventsOn !== 'function') return;
        wailsBridgedEvents[eventName] = true;
        window.runtime.EventsOn(eventName, function (payload) {
            emitLocal(eventName, payload);
        });
    }

    function connectWebSocket() {
        if (detectedMode !== 'http') return;
        if (ws && (ws.readyState === WebSocket.OPEN || ws.readyState === WebSocket.CONNECTING)) return;

        wsShouldReconnect = true;
        wsStatus = 'connecting';
        var proto = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
        var wsUrl = proto + '//' + window.location.host + '/api/ws';
        if (authToken) {
            wsUrl += '?token=' + encodeURIComponent(authToken);
        }

        try {
            ws = new WebSocket(wsUrl);
        } catch (err) {
            scheduleWsReconnect();
            return;
        }

        ws.onopen = function () {
            wsStatus = 'connected';
            wsReconnectDelay = 500;
            emitLocal('ws:connected', { connected: true });
        };

        ws.onmessage = function (ev) {
            if (!ev || !ev.data) return;
            try {
                var msg = JSON.parse(ev.data);
                if (msg && msg.event) {
                    emitLocal(msg.event, msg.data);
                }
            } catch (err) {
                console.warn('[HexAPI] invalid WS frame:', err);
            }
        };

        ws.onerror = function () {
            // onclose handles reconnect
        };

        ws.onclose = function () {
            ws = null;
            var wasConnected = wsStatus === 'connected';
            wsStatus = 'disconnected';
            if (wasConnected) {
                emitLocal('ws:disconnected', { connected: false });
            }
            if (wsShouldReconnect) {
                scheduleWsReconnect();
            }
        };
    }

    function scheduleWsReconnect() {
        if (wsReconnectTimer) clearTimeout(wsReconnectTimer);
        var jitter = Math.floor(Math.random() * 250);
        var delay = wsReconnectDelay + jitter;
        wsReconnectDelay = Math.min(wsReconnectDelay * 2, 10000);
        wsReconnectTimer = setTimeout(function () {
            wsReconnectTimer = null;
            connectWebSocket();
        }, delay);
    }

    // In Wails mode, discover the co-hosted local HTTP daemon port+token via App.GetServerInfo()
    function ensureLocalServerInfo() {
        if (detectedMode !== 'wails') return Promise.resolve(null);
        if (localServerInfo) return Promise.resolve(localServerInfo);
        if (localServerInfoPromise) return localServerInfoPromise;

        localServerInfoPromise = (async function () {
            var app = window.go && window.go.main && window.go.main.App;
            if (!app || typeof app.GetServerInfo !== 'function') return null;
            try {
                var info = await app.GetServerInfo();
                if (info && info.port) {
                    localServerInfo = info;
                    return info;
                }
            } catch (e) { /* ignore */ }
            return null;
        })().finally(function () {
            if (!localServerInfo) localServerInfoPromise = null;
        });

        return localServerInfoPromise;
    }

    function finalizeMode(mode) {
        detectedMode = mode;
        if (mode === 'wails') {
            wsStatus = 'wails';
            Object.keys(eventListeners).forEach(function (evName) {
                if (evName !== '*') bridgeWailsEvent(evName);
            });
            // Pre-warm local daemon info so thumbnails & /api/ue/* work seamlessly in standalone Wails
            ensureLocalServerInfo();
        } else {
            connectWebSocket();
        }
        return { mode: mode, embeddedUE: isEmbeddedUE() };
    }

    function ready() {
        if (readyPromise) return readyPromise;
        readyPromise = new Promise(function (resolve) {
            if (hasWailsApp()) {
                resolve(finalizeMode('wails'));
                return;
            }
            if (isLikelyHttpDaemon()) {
                resolve(finalizeMode('http'));
                return;
            }
            // Running under wails.localhost where window.go may finish injecting asynchronously.
            var attempts = 0;
            var maxAttempts = 60; // ~2.4s max wait
            var timer = setInterval(function () {
                attempts++;
                if (hasWailsApp()) {
                    clearInterval(timer);
                    resolve(finalizeMode('wails'));
                } else if (attempts >= maxAttempts) {
                    clearInterval(timer);
                    resolve(finalizeMode('http'));
                }
            }, 40);
        });
        return readyPromise;
    }

    function isEmbeddedUE() {
        return urlEmbed === 'ue' || safeSessionGet('hexnote_embed') === 'ue' || hasUEBridge();
    }

    function getStartupDriveFolderId() {
        return startupDriveFolderId;
    }

    function getStartupDocParams() {
        return {
            docId: startupDocParams.docId,
            driveFileId: startupDocParams.driveFileId,
            path: startupDocParams.path,
        };
    }

    function getToken() {
        if (detectedMode === 'wails' && localServerInfo && localServerInfo.token) {
            return localServerInfo.token;
        }
        return authToken;
    }

    function mode() {
        return detectedMode || (hasWailsApp() ? 'wails' : 'http');
    }

    function wsState() {
        return wsStatus;
    }

    // Parse structured PublishConflictError / HashConflictError from either
    // HTTP `{conflict: ...}` or Wails stringified `"PUBLISH_CONFLICT:{...}"` / `"HASH_CONFLICT:{...}"`.
    function extractConflictFromError(err) {
        if (!err) return null;
        if (err.conflict && typeof err.conflict === 'object') return err.conflict;
        var msg = typeof err === 'string' ? err : (err.message || String(err));
        var prefixes = ['PUBLISH_CONFLICT:', 'HASH_CONFLICT:', 'publish_conflict:', 'hash_conflict:'];
        for (var i = 0; i < prefixes.length; i++) {
            var idx = msg.indexOf(prefixes[i]);
            if (idx !== -1) {
                var jsonPart = msg.slice(idx + prefixes[i].length).trim();
                try {
                    var parsed = JSON.parse(jsonPart);
                    if (parsed && typeof parsed === 'object') return parsed;
                } catch (e) { /* continue */ }
            }
        }
        var firstBrace = msg.indexOf('{');
        var lastBrace = msg.lastIndexOf('}');
        if (firstBrace !== -1 && lastBrace > firstBrace) {
            try {
                var obj = JSON.parse(msg.slice(firstBrace, lastBrace + 1));
                if (obj && (obj.remoteContent !== undefined || obj.remoteModifiedAt !== undefined || obj.expectedHash !== undefined)) {
                    return obj;
                }
            } catch (e) { /* ignore */ }
        }
        return null;
    }

    async function apiFetch(path, opts) {
        await ready();
        opts = opts || {};
        var headers = {};
        if (opts.headers) {
            if (opts.headers instanceof Headers) {
                opts.headers.forEach(function (v, k) { headers[k] = v; });
            } else {
                Object.keys(opts.headers).forEach(function (k) { headers[k] = opts.headers[k]; });
            }
        }

        var url = path;
        var tok = authToken;

        if (detectedMode === 'wails' && !/^https?:\/\//i.test(path)) {
            var info = await ensureLocalServerInfo();
            if (info && info.port) {
                url = 'http://127.0.0.1:' + info.port + (path.charAt(0) === '/' ? path : '/' + path);
                if (info.token) tok = info.token;
            }
        }

        if (tok && !headers['Authorization'] && !headers['authorization']) {
            headers['Authorization'] = 'Bearer ' + tok;
        }

        var fetchOpts = Object.assign({}, opts, { headers: headers });
        return window.fetch(url, fetchOpts);
    }

    async function call(method) {
        var args = Array.prototype.slice.call(arguments, 1);
        await ready();

        if (detectedMode === 'wails') {
            var app = window.go && window.go.main && window.go.main.App;
            if (app && typeof app[method] === 'function') {
                try {
                    return await app[method].apply(app, args);
                } catch (err) {
                    var wrapped = err instanceof Error ? err : new Error(typeof err === 'string' ? err : (err && err.message) || String(err));
                    var conflict = extractConflictFromError(err);
                    if (conflict) wrapped.conflict = conflict;
                    throw wrapped;
                }
            }
            var info = await ensureLocalServerInfo();
            if (!info || !info.port) {
                throw new Error('RPC method not available: ' + method);
            }
        }

        var res = await apiFetch('/api/rpc/' + encodeURIComponent(method), {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ args: args }),
        });

        var payload = null;
        var text = await res.text();
        if (text) {
            try { payload = JSON.parse(text); } catch (e) { payload = { error: text }; }
        }

        if (payload && payload.conflict) {
            var conflictErr = new Error(payload.error || 'Conflict detected');
            conflictErr.conflict = payload.conflict;
            throw conflictErr;
        }

        if (!res.ok || (payload && payload.error)) {
            var rpcErr = new Error((payload && payload.error) || ('RPC ' + method + ' failed (HTTP ' + res.status + ')'));
            var parsedConflict = extractConflictFromError(rpcErr);
            if (parsedConflict) rpcErr.conflict = parsedConflict;
            throw rpcErr;
        }

        return payload ? payload.result : undefined;
    }

    function on(eventName, fn) {
        if (!eventName || typeof fn !== 'function') return function () {};
        if (!eventListeners[eventName]) {
            eventListeners[eventName] = [];
        }
        if (eventListeners[eventName].indexOf(fn) === -1) {
            eventListeners[eventName].push(fn);
        }
        if (detectedMode === 'wails' && eventName !== '*') {
            bridgeWailsEvent(eventName);
        }
        return function unsubscribe() {
            off(eventName, fn);
        };
    }

    function off(eventName, fn) {
        var list = eventListeners[eventName];
        if (!list) return;
        var idx = list.indexOf(fn);
        if (idx !== -1) list.splice(idx, 1);
    }

    function openExternalURL(url) {
        if (!url || typeof url !== 'string') return;
        if (!/^(https?:\/\/|mailto:)/i.test(url)) return;

        if (hasUEBridge() && typeof window.ue.hexnote.openexternalurl === 'function') {
            try {
                window.ue.hexnote.openexternalurl(url);
                return;
            } catch (e) { /* fall through */ }
        }
        if (window.runtime && typeof window.runtime.BrowserOpenURL === 'function') {
            window.runtime.BrowserOpenURL(url);
            return;
        }
        // In HTTP / headless mode, prefer backend OpenExternalURL (uses OS browser cleanly from embedded panes)
        call('OpenExternalURL', url).catch(function () {
            window.open(url, '_blank', 'noopener,noreferrer');
        });
    }

    window.HexAPI = {
        ready: ready,
        mode: mode,
        call: call,
        on: on,
        off: off,
        openExternalURL: openExternalURL,
        isEmbeddedUE: isEmbeddedUE,
        getStartupDriveFolderId: getStartupDriveFolderId,
        getStartupDocParams: getStartupDocParams,
        getToken: getToken,
        apiFetch: apiFetch,
        wsState: wsState,
    };

    // =========================================================================
    // window.HexUE — Unreal Engine Bridge (direct BindUObject + Daemon Proxy)
    // =========================================================================

    var lastStatusCache = null;

    function getBridge() {
        return (window.ue && window.ue.hexnote) ? window.ue.hexnote : null;
    }

    function parseBridgePayload(val) {
        if (val === undefined || val === null) return null;
        if (typeof val === 'string') {
            var trimmed = val.trim();
            if (!trimmed) return null;
            try { return JSON.parse(trimmed); } catch (e) { return { raw: val }; }
        }
        return val;
    }

    async function callUEBridge(fnName, args) {
        var bridge = getBridge();
        if (!bridge || typeof bridge[fnName] !== 'function') {
            return { used: false, value: null };
        }
        var raw = await bridge[fnName].apply(bridge, args || []);
        return { used: true, value: parseBridgePayload(raw) };
    }

    async function proxyRequest(method, endpoint, body, projectName) {
        var payload = { method: method || 'GET', endpoint: endpoint };
        if (body !== undefined && body !== null) {
            payload.body = body;
        }
        if (projectName) {
            payload.projectName = projectName;
        }

        // In Wails mode, prefer App.UEProxy when available (avoids CORS/port dependency)
        if (mode() === 'wails') {
            var app = window.go && window.go.main && window.go.main.App;
            if (app && typeof app.UEProxy === 'function') {
                var bodyJson = (body !== undefined && body !== null) ? JSON.stringify(body) : '';
                var rpcRes = await app.UEProxy(payload.method, payload.endpoint, bodyJson, projectName || '');
                return parseBridgePayload(rpcRes);
            }
        }

        var res = await apiFetch('/api/ue/proxy', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify(payload),
        });

        var contentType = (res.headers && res.headers.get('content-type')) || '';
        if (!res.ok) {
            var errText = await res.text().catch(function () { return ''; });
            var errObj = parseBridgePayload(errText);
            var err = new Error((errObj && (errObj.error || errObj.message)) || ('UE proxy HTTP ' + res.status));
            if (errObj && errObj.offline) err.offline = true;
            throw err;
        }

        if (contentType.indexOf('image/') === 0) {
            return await res.blob();
        }

        var txt = await res.text();
        return parseBridgePayload(txt);
    }

    async function getStatus() {
        try {
            var direct = await callUEBridge('getstatus', []);
            if (direct.used && direct.value) {
                var s = direct.value;
                lastStatusCache = Object.assign({ connected: s.connected !== false }, s);
                return lastStatusCache;
            }
        } catch (e) {
            // Fall through to daemon proxy
        }

        try {
            var data = await proxyRequest('GET', '/ue/status', null);
            if (data && typeof data === 'object' && data.connected !== false && !data.error && !data.offline) {
                lastStatusCache = Object.assign({ connected: true }, data);
                return lastStatusCache;
            }
        } catch (e) {
            // UE offline or unreachable
        }

        lastStatusCache = { connected: false };
        return lastStatusCache;
    }

    async function navigate(uri) {
        if (!uri) return { ok: false, error: 'Empty URI' };
        try {
            var direct = await callUEBridge('navigateuri', [uri]);
            if (direct.used) {
                var val = direct.value;
                if (typeof val === 'boolean') return { ok: val };
                if (val && typeof val === 'object') return val;
                return { ok: true };
            }
        } catch (e) {
            return { ok: false, error: e.message || String(e) };
        }

        try {
            var res = await proxyRequest('POST', '/ue/navigate', { uri: uri });
            if (res && typeof res === 'object') return res;
            return { ok: true };
        } catch (e) {
            return { ok: false, error: e.message || String(e) };
        }
    }

    function normalizeAssets(raw) {
        var list = Array.isArray(raw) ? raw : (raw && Array.isArray(raw.assets) ? raw.assets : (raw && Array.isArray(raw.results) ? raw.results : []));
        return list.map(function (a) {
            var path = a.path || a.packagePath || '';
            var name = a.name || a.label || (path ? path.split('/').pop().split('.')[0] : 'Asset');
            var uri = a.uri || (path ? 'ue://asset/' + path.replace(/^\/+/, '').split('.')[0] : '');
            return {
                name: name,
                label: name,
                path: path,
                packagePath: a.packagePath || path,
                className: a.class || a.className || '',
                uri: uri,
                refType: 'asset',
            };
        });
    }

    function normalizeActors(raw) {
        var list = Array.isArray(raw) ? raw : (raw && Array.isArray(raw.actors) ? raw.actors : (raw && Array.isArray(raw.results) ? raw.results : []));
        return list.map(function (a) {
            var label = a.label || a.name || 'Actor';
            var mapPath = a.mapPath || a.level || '';
            var uri = a.uri || '';
            if (!uri && mapPath && a.guid) {
                uri = 'ue://actor/' + mapPath.replace(/^\/+/, '') + '?guid=' + encodeURIComponent(a.guid) + '&label=' + encodeURIComponent(label);
            }
            return {
                label: label,
                name: a.name || label,
                guid: a.guid || '',
                className: a.class || a.className || '',
                mapPath: mapPath,
                loaded: a.loaded !== false,
                uri: uri,
                refType: 'actor',
            };
        });
    }

    function normalizeCpp(raw) {
        var list = Array.isArray(raw) ? raw : (raw && Array.isArray(raw.results) ? raw.results : (raw && Array.isArray(raw.symbols) ? raw.symbols : []));
        return list.map(function (c) {
            var file = c.file || c.path || '';
            var symbol = c.symbol || c.uclass || (file ? file.split('/').pop() : 'C++');
            var uri = c.uri || '';
            if (!uri && file) {
                var cleanFile = file.replace(/^\/+/, '');
                uri = 'ue://cpp/' + cleanFile;
                var qParts = [];
                if (c.symbol) qParts.push('symbol=' + encodeURIComponent(c.symbol));
                if (c.uclass) qParts.push('uclass=' + encodeURIComponent(c.uclass));
                if (c.line) qParts.push('line=' + encodeURIComponent(c.line));
                if (qParts.length) uri += '?' + qParts.join('&');
            }
            return {
                label: symbol,
                symbol: c.symbol || '',
                uclass: c.uclass || '',
                file: file,
                line: c.line || 0,
                uri: uri,
                refType: 'cpp',
            };
        });
    }

    async function searchAssets(q, classFilter, limit) {
        q = q || '';
        classFilter = classFilter || '';
        limit = limit || 25;
        try {
            var direct = await callUEBridge('searchassets', [q, classFilter, limit]);
            if (direct.used) return normalizeAssets(direct.value);
        } catch (e) { /* fall through */ }

        try {
            var qs = 'q=' + encodeURIComponent(q) + '&class=' + encodeURIComponent(classFilter) + '&limit=' + encodeURIComponent(limit);
            var res = await proxyRequest('GET', '/ue/search/assets?' + qs, null);
            return normalizeAssets(res);
        } catch (e) {
            return [];
        }
    }

    async function searchActors(q, levelFilter, limit) {
        q = q || '';
        levelFilter = levelFilter || '';
        limit = limit || 25;
        try {
            var direct = await callUEBridge('searchactors', [q, levelFilter, limit]);
            if (direct.used) return normalizeActors(direct.value);
        } catch (e) { /* fall through */ }

        try {
            var qs = 'q=' + encodeURIComponent(q) + '&level=' + encodeURIComponent(levelFilter) + '&limit=' + encodeURIComponent(limit);
            var res = await proxyRequest('GET', '/ue/search/actors?' + qs, null);
            return normalizeActors(res);
        } catch (e) {
            return [];
        }
    }

    async function searchCpp(q, symbol, limit) {
        q = q || '';
        symbol = symbol || '';
        limit = limit || 25;
        try {
            var direct = await callUEBridge('searchcpp', [q, symbol, limit]);
            if (direct.used) return normalizeCpp(direct.value);
        } catch (e) { /* fall through */ }

        try {
            var qs = 'q=' + encodeURIComponent(q) + '&symbol=' + encodeURIComponent(symbol) + '&limit=' + encodeURIComponent(limit);
            var res = await proxyRequest('GET', '/ue/search/cpp?' + qs, null);
            return normalizeCpp(res);
        } catch (e) {
            return [];
        }
    }

    async function inspectBlueprint(path) {
        if (!path) return null;
        try {
            var direct = await callUEBridge('inspectblueprint', [path]);
            if (direct.used) return direct.value;
        } catch (e) { /* fall through */ }

        try {
            return await proxyRequest('GET', '/ue/inspect/blueprint?path=' + encodeURIComponent(path), null);
        } catch (e) {
            return null;
        }
    }

    function normalizeValidationResults(raw) {
        var arr = Array.isArray(raw) ? raw : (raw && Array.isArray(raw.results) ? raw.results : []);
        var byUri = Object.create(null);
        arr.forEach(function (item) {
            if (item && item.uri) {
                byUri[item.uri] = {
                    uri: item.uri,
                    valid: !!item.valid,
                    redirectUri: item.redirectUri || '',
                    suggestion: item.suggestion || '',
                    reason: item.reason || '',
                };
            }
        });
        return { results: arr, byUri: byUri };
    }

    async function validateLinks(uris) {
        if (!uris || !uris.length) return { results: [], byUri: Object.create(null) };
        var seen = Object.create(null);
        var unique = [];
        uris.forEach(function (u) {
            if (u && !seen[u]) { seen[u] = true; unique.push(u); }
        });

        try {
            var direct = await callUEBridge('validatelinks', [JSON.stringify(unique)]);
            if (direct.used) return normalizeValidationResults(direct.value);
        } catch (e) { /* fall through */ }

        try {
            var res = await proxyRequest('POST', '/ue/validate-links', { uris: unique });
            return normalizeValidationResults(res);
        } catch (e) {
            return { results: [], byUri: Object.create(null) };
        }
    }

    async function captureViewport() {
        var raw = null;
        try {
            var direct = await callUEBridge('captureviewport', []);
            if (direct.used) raw = direct.value;
        } catch (e) {
            return { ok: false, error: e.message || String(e) };
        }

        if (!raw) {
            try {
                raw = await proxyRequest('POST', '/ue/capture-viewport', {});
            } catch (e) {
                return { ok: false, error: e.message || String(e) };
            }
        }

        if (!raw || typeof raw !== 'object') {
            return { ok: false, error: 'Empty viewport capture response' };
        }
        var b64 = raw.imageBase64 || raw.pngBase64 || '';
        if (!b64 || raw.ok === false) {
            return { ok: false, error: raw.error || 'Failed to capture Unreal viewport' };
        }
        return {
            ok: true,
            imageBase64: b64,
            cameraUri: raw.cameraUri || '',
            mapPath: raw.mapPath || '',
            width: raw.width || 0,
            height: raw.height || 0,
            filename: raw.filename || ('viewport_' + Date.now() + '.png'),
        };
    }

    async function pickExportDirectory() {
        try {
            var direct = await callUEBridge('pickexportdirectory', []);
            if (direct.used && direct.value) {
                return direct.value;
            }
        } catch (e) { /* ignore */ }
        return null;
    }

    function normalizeAssetPath(assetPath) {
        if (!assetPath) return '';
        var p = String(assetPath).trim();
        if (p.indexOf('ue://asset/') === 0) {
            p = p.slice('ue://asset/'.length).split('?')[0].split('#')[0];
        } else if (p.indexOf('ue://bp-node/') === 0) {
            p = p.slice('ue://bp-node/'.length).split('?')[0].split('#')[0];
        } else if (p.indexOf('ue://datatable/') === 0) {
            p = p.slice('ue://datatable/'.length).split('?')[0].split('#')[0];
        }
        if (!p) return '';
        if (p.charAt(0) !== '/') p = '/' + p;
        return p;
    }

    // Returns a direct <img src> URL to HexNote's `/api/ue/thumbnail?path=...&token=...` endpoint
    // (works in both HTTP/UE mode and standalone Wails mode once GetServerInfo() resolves).
    function getThumbnailUrl(assetPath) {
        var norm = normalizeAssetPath(assetPath);
        if (!norm) return '';
        var qs = '?path=' + encodeURIComponent(norm);
        if (detectedMode === 'wails') {
            if (!localServerInfo || !localServerInfo.port) return '';
            if (localServerInfo.token) qs += '&token=' + encodeURIComponent(localServerInfo.token);
            return 'http://127.0.0.1:' + localServerInfo.port + '/api/ue/thumbnail' + qs;
        }
        if (authToken) qs += '&token=' + encodeURIComponent(authToken);
        return '/api/ue/thumbnail' + qs;
    }

    async function getBacklinks(targetPath, targetGuid) {
        try {
            if (mode() === 'wails' && window.go && window.go.main && window.go.main.App && typeof window.go.main.App.GetBacklinks === 'function') {
                return (await window.go.main.App.GetBacklinks(targetPath || '', targetGuid || '')) || [];
            }
            var qs = 'target=' + encodeURIComponent(targetPath || '');
            if (targetGuid) qs += '&guid=' + encodeURIComponent(targetGuid);
            var res = await apiFetch('/api/ue/backlinks?' + qs);
            if (!res.ok) return [];
            var data = await res.json();
            return Array.isArray(data) ? data : (data && Array.isArray(data.backlinks) ? data.backlinks : []);
        } catch (e) {
            return [];
        }
    }

    async function rewriteRef(oldPath, newPath) {
        if (mode() === 'wails' && window.go && window.go.main && window.go.main.App && typeof window.go.main.App.RewriteUEReference === 'function') {
            return { ok: true, updatedDocIds: await window.go.main.App.RewriteUEReference(oldPath, newPath) };
        }
        var res = await apiFetch('/api/ue/rewrite-ref', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ oldPath: oldPath, newPath: newPath }),
        });
        if (!res.ok) {
            throw new Error('Failed to rewrite reference (HTTP ' + res.status + ')');
        }
        return await res.json();
    }

    async function getInstances() {
        try {
            if (mode() === 'wails' && window.go && window.go.main && window.go.main.App && typeof window.go.main.App.GetUEInstances === 'function') {
                return (await window.go.main.App.GetUEInstances()) || [];
            }
            var res = await apiFetch('/api/ue/instances');
            if (!res.ok) return [];
            var data = await res.json();
            return Array.isArray(data) ? data : (data && Array.isArray(data.instances) ? data.instances : []);
        } catch (e) {
            return [];
        }
    }

    window.HexUE = {
        isDirectBridge: hasUEBridge,
        getStatus: getStatus,
        getLastStatus: function () { return lastStatusCache; },
        navigate: navigate,
        searchAssets: searchAssets,
        searchActors: searchActors,
        searchCpp: searchCpp,
        inspectBlueprint: inspectBlueprint,
        validateLinks: validateLinks,
        captureViewport: captureViewport,
        pickExportDirectory: pickExportDirectory,
        getThumbnailUrl: getThumbnailUrl,
        getBacklinks: getBacklinks,
        rewriteRef: rewriteRef,
        getInstances: getInstances,
    };
})();
