// Image gallery blocks for the HexNote editor: a swipeable carousel.
//
// A gallery is an ordinary fenced code block whose language is "gallery" and
// whose lines are markdown images:
//
//   ```gallery
//   ![Castle](/images/<workspace>/img-castle-1a2b3c4d.png)
//   ![Forest](/images/<workspace>/img-forest-5e6f7a8b.png)
//   ```
//
// Why a fenced block and not a new node type or a folder-backed page: the
// stored markdown stays plain text, and the image links use the same form as
// any other image, so publishing (assets/ upload), Drive link rewriting
// (internal/drive/images.go is not fence-aware, on purpose) and teammates'
// image downloads all work without backend changes. Same pattern as
// mermaid-block.js; see that file for why this is a raw ProseMirror node view.
//
// The image list is shown (and editable as text) only while the cursor is in
// the block; the Edit/Done button toggles that. Clicking a slide opens a
// full-window viewer with zoom and pan (openViewer below).
//
// TODO(v2): captions under slides.
(function () {
    'use strict';

    var LANGUAGE = 'gallery';
    var IMAGE_LINE_RE = /^\s*!\[([^\]]*)\]\(\s*<?([^)\s>]+)>?\s*\)\s*$/;
    // Only same-origin paths and http(s): gallery text arrives from shared Drive folders.
    var SAFE_SRC_RE = /^(https?:\/\/|\/(?!\/)|\.{1,2}\/|assets\/)/i;

    var liveViews = [];

    // Returns [{alt, src}] for every well-formed image line; other lines are ignored.
    function parse(text) {
        var images = [];
        (text || '').split('\n').forEach(function (line) {
            var m = IMAGE_LINE_RE.exec(line);
            if (m && SAFE_SRC_RE.test(m[2])) images.push({ alt: m[1], src: m[2] });
        });
        return images;
    }

    function imageLine(image) {
        var alt = String(image.alt || '').replace(/[\[\]\r\n]/g, '');
        return '![' + alt + '](' + image.src + ')';
    }

    function button(className, label, text) {
        var b = document.createElement('button');
        b.type = 'button';
        b.className = className;
        b.setAttribute('aria-label', label);
        b.title = label;
        b.textContent = text;
        return b;
    }

    function createGalleryView(editor, node, getPos) {
        var dom = document.createElement('div');
        dom.className = 'gallery-block';

        var pre = document.createElement('pre');
        var code = document.createElement('code');
        code.className = 'language-' + LANGUAGE;
        pre.appendChild(code);

        var ui = document.createElement('div');
        ui.className = 'gallery-ui';
        ui.contentEditable = 'false';

        var viewport = document.createElement('div');
        viewport.className = 'gallery-viewport';
        viewport.tabIndex = 0;
        viewport.setAttribute('role', 'region');
        viewport.setAttribute('aria-roledescription', 'carousel');
        viewport.setAttribute('aria-label', 'Image gallery. Click an image to enlarge it.');

        var track = document.createElement('div');
        track.className = 'gallery-track';
        viewport.appendChild(track);

        var prev = button('gallery-nav gallery-prev', 'Previous image', '\u2039');
        var next = button('gallery-nav gallery-next', 'Next image', '\u203A');

        var footer = document.createElement('div');
        footer.className = 'gallery-footer';
        var dots = document.createElement('div');
        dots.className = 'gallery-dots';
        var counter = document.createElement('span');
        counter.className = 'gallery-counter';
        var edit = button('gallery-edit', 'Show the image list to edit it', 'Edit');
        footer.appendChild(counter);
        footer.appendChild(dots);
        footer.appendChild(edit);

        var empty = document.createElement('div');
        empty.className = 'gallery-empty';
        empty.textContent = 'Empty gallery \u2014 drop images here';

        // The stage wraps the slides and arrows so the arrows centre on the image at any height.
        var stage = document.createElement('div');
        stage.className = 'gallery-stage';
        stage.appendChild(viewport);
        stage.appendChild(prev);
        stage.appendChild(next);

        ui.appendChild(stage);
        ui.appendChild(empty);
        ui.appendChild(footer);
        dom.appendChild(pre);
        dom.appendChild(ui);

        var destroyed = false;
        var renderedKey = null;
        var images = [];
        var index = 0;

        function slideWidth() { return viewport.clientWidth || 1; }

        function setIndex(i, smooth) {
            if (!images.length) return;
            index = Math.max(0, Math.min(images.length - 1, i));
            viewport.scrollTo({ left: index * slideWidth(), behavior: smooth ? 'smooth' : 'auto' });
            syncIndicators();
        }

        function syncIndicators() {
            var n = images.length;
            counter.textContent = n ? (index + 1) + ' / ' + n : '';
            prev.disabled = index <= 0;
            next.disabled = index >= n - 1;
            Array.prototype.forEach.call(dots.children, function (d, i) {
                d.classList.toggle('is-active', i === index);
                d.setAttribute('aria-current', i === index ? 'true' : 'false');
            });
        }

        function render() {
            images = parse(node.textContent);
            var key = JSON.stringify(images);
            if (key === renderedKey) return;
            renderedKey = key;

            track.innerHTML = '';
            dots.innerHTML = '';
            images.forEach(function (image, i) {
                var slide = document.createElement('div');
                slide.className = 'gallery-slide';
                slide.setAttribute('role', 'group');
                slide.setAttribute('aria-label', (i + 1) + ' of ' + images.length);
                var img = document.createElement('img');
                img.src = image.src;
                img.alt = image.alt;
                img.draggable = false;
                img.loading = 'lazy';
                slide.appendChild(img);
                track.appendChild(slide);

                var dot = button('gallery-dot', 'Show image ' + (i + 1), '');
                dot.addEventListener('click', function () { setIndex(i, true); });
                dots.appendChild(dot);
            });

            var n = images.length;
            dom.classList.toggle('is-empty', n === 0);
            dom.classList.toggle('is-single', n === 1);
            // Keep the same slide in view after an edit, clamped to the new length.
            requestAnimationFrame(function () { if (!destroyed) setIndex(index, false); });
            syncIndicators();
        }

        // Swipe: native horizontal scrolling with scroll-snap handles touch and
        // trackpads; the index follows wherever the scroll settles.
        var scrollTimer = null;
        viewport.addEventListener('scroll', function () {
            clearTimeout(scrollTimer);
            scrollTimer = setTimeout(function () {
                var i = Math.round(viewport.scrollLeft / slideWidth());
                if (i !== index) { index = i; syncIndicators(); }
            }, 80);
        });

        // Mouse drag-to-swipe (touch already scrolls natively).
        var drag = null;
        var suppressClick = false; // a mouse drag ends with a click we must ignore
        viewport.addEventListener('pointerdown', function (e) {
            if (e.pointerType !== 'mouse' || e.button !== 0 || images.length < 2) return;
            drag = { x: e.clientX, left: viewport.scrollLeft, moved: false };
            viewport.setPointerCapture(e.pointerId);
            viewport.classList.add('is-dragging');
        });
        viewport.addEventListener('pointermove', function (e) {
            if (!drag) return;
            var dx = e.clientX - drag.x;
            if (Math.abs(dx) > 3) drag.moved = true;
            viewport.scrollLeft = drag.left - dx;
        });
        function endDrag(e) {
            if (!drag) return;
            var dx = e.clientX - drag.x;
            var threshold = slideWidth() * 0.15;
            var target = index;
            if (dx < -threshold) target = index + 1;
            else if (dx > threshold) target = index - 1;
            suppressClick = drag.moved;
            drag = null;
            viewport.classList.remove('is-dragging');
            setIndex(target, true);
        }
        viewport.addEventListener('pointerup', endDrag);
        viewport.addEventListener('pointercancel', endDrag);

        // Click (or tap) a slide to open it full-window with zoom.
        viewport.addEventListener('click', function (e) {
            if (suppressClick) { suppressClick = false; return; }
            // Only the current slide is ever in view, so open that one. (Don't look at
            // e.target: the mouse-drag pointer capture retargets the click to the viewport.)
            if (!images.length) return;
            openViewer(images, index, function (i) { setIndex(i, false); });
        });

        viewport.addEventListener('keydown', function (e) {
            if (e.key === 'Enter' && images.length) {
                e.preventDefault();
                openViewer(images, index, function (i) { setIndex(i, false); });
            } else if (e.key === 'ArrowLeft') { setIndex(index - 1, true); e.preventDefault(); }
            else if (e.key === 'ArrowRight') { setIndex(index + 1, true); e.preventDefault(); }
            else if (e.key === 'Home') { setIndex(0, true); e.preventDefault(); }
            else if (e.key === 'End') { setIndex(images.length - 1, true); e.preventDefault(); }
        });

        prev.addEventListener('click', function () { setIndex(index - 1, true); });
        next.addEventListener('click', function () { setIndex(index + 1, true); });

        function enterEditing() {
            var pos = getPos();
            if (typeof pos !== 'number') return;
            editor.chain().focus().setTextSelection(pos + node.nodeSize - 1).run();
        }
        // Selecting the whole block moves the cursor out of the list (so it hides)
        // while keeping the gallery selected; Delete then removes the gallery.
        function leaveEditing() {
            var pos = getPos();
            if (typeof pos !== 'number') return;
            editor.chain().focus().setNodeSelection(pos).run();
        }
        // Edit shows the image list, Done hides it. (It used to only show it, so with
        // the list already open - as right after inserting - it seemed to do nothing.)
        edit.addEventListener('click', function () {
            if (dom.classList.contains('is-editing')) leaveEditing();
            else enterEditing();
        });
        empty.addEventListener('mousedown', function (e) { e.preventDefault(); enterEditing(); });

        // The image list is visible only while the selection is inside this block.
        function syncEditing() {
            if (destroyed) return;
            var pos = getPos();
            if (typeof pos !== 'number') return;
            var sel = editor.state.selection;
            var inside = sel.from > pos && sel.to < pos + node.nodeSize;
            if (inside === dom.classList.contains('is-editing')) return;
            dom.classList.toggle('is-editing', inside);
            edit.textContent = inside ? 'Done' : 'Edit';
            edit.setAttribute('aria-label', inside ? 'Hide the image list' : 'Show the image list to edit it');
            edit.title = edit.getAttribute('aria-label');
        }

        // Re-snap when the editor width changes so a slide never sits half in view.
        var resizeObserver = new ResizeObserver(function () { if (!drag) setIndex(index, false); });
        resizeObserver.observe(viewport);

        editor.on('transaction', syncEditing);
        setTimeout(syncEditing, 0); // editor.state is not yet current while the view is being built
        render();

        var view = {
            dom: dom,
            contentDOM: code,
            getPos: getPos,
            update: function (updated) {
                // Returning false makes ProseMirror rebuild the view (e.g. as a plain code block).
                if (updated.type !== node.type || updated.attrs.language !== LANGUAGE) return false;
                node = updated;
                render();
                return true;
            },
            // The carousel handles its own pointer and key events.
            stopEvent: function (event) {
                // Let file drops reach the editor's handleDrop, which adds them to this gallery.
                if (event.type === 'drop' || event.type === 'dragover' || event.type === 'dragenter') return false;
                return ui.contains(event.target);
            },
            // Carousel DOM is ours; only edits inside the source are document changes.
            ignoreMutation: function (mutation) { return !code.contains(mutation.target); },
            destroy: function () {
                destroyed = true;
                clearTimeout(scrollTimer);
                resizeObserver.disconnect();
                editor.off('transaction', syncEditing);
                var i = liveViews.indexOf(view);
                if (i !== -1) liveViews.splice(i, 1);
            },
        };
        view.dom.__hexGallery = view;
        liveViews.push(view);
        return view;
    }

    // Full-window image viewer: wheel, Ctrl+wheel (trackpad pinch) or two-finger
    // pinch zooms around the pointer, drag pans, double-click toggles zoom, arrows
    // and swipes change image. onClose(index) receives the image it ended on.
    var MIN_ZOOM = 1, MAX_ZOOM = 8;

    function openViewer(images, start, onClose) {
        var returnFocus = document.activeElement;
        var i = start, scale = 1, tx = 0, ty = 0;

        var overlay = document.createElement('div');
        overlay.className = 'gallery-viewer';
        overlay.setAttribute('role', 'dialog');
        overlay.setAttribute('aria-modal', 'true');
        overlay.setAttribute('aria-label', 'Image viewer');
        overlay.tabIndex = -1;

        var stage = document.createElement('div');
        stage.className = 'gallery-viewer-stage';
        var img = document.createElement('img');
        img.draggable = false;
        stage.appendChild(img);

        var bar = document.createElement('div');
        bar.className = 'gallery-viewer-bar';
        var counter = document.createElement('span');
        counter.className = 'gallery-viewer-counter';
        var zoomOut = button('gallery-viewer-btn', 'Zoom out (-)', '\u2212');
        var zoomLabel = button('gallery-viewer-btn gallery-viewer-zoom', 'Fit to window (0)', '100%');
        var zoomIn = button('gallery-viewer-btn', 'Zoom in (+)', '+');
        var close = button('gallery-viewer-btn gallery-viewer-close', 'Close (Esc)', '\u00D7');
        [counter, zoomOut, zoomLabel, zoomIn, close].forEach(function (el) { bar.appendChild(el); });

        var prev = button('gallery-viewer-nav gallery-viewer-prev', 'Previous image', '\u2039');
        var next = button('gallery-viewer-nav gallery-viewer-next', 'Next image', '\u203A');

        overlay.appendChild(stage);
        overlay.appendChild(prev);
        overlay.appendChild(next);
        overlay.appendChild(bar);
        document.body.appendChild(overlay);

        function apply() {
            img.style.transform = 'translate(' + tx + 'px, ' + ty + 'px) scale(' + scale + ')';
            zoomLabel.textContent = Math.round(scale * 100) + '%';
            overlay.classList.toggle('is-zoomed', scale > 1);
        }

        // Zoom to s, keeping screen point (px, py) over the same spot of the image.
        // The image scales around its centre (c), offset by (tx, ty).
        function zoomTo(s, px, py) {
            s = Math.max(MIN_ZOOM, Math.min(MAX_ZOOM, s));
            if (s === MIN_ZOOM) { scale = s; tx = 0; ty = 0; apply(); return; }
            var r = stage.getBoundingClientRect();
            var cx = r.left + r.width / 2, cy = r.top + r.height / 2;
            if (typeof px !== 'number') { px = cx; py = cy; }
            tx = px - cx - (s / scale) * (px - cx - tx);
            ty = py - cy - (s / scale) * (py - cy - ty);
            scale = s;
            apply();
        }

        function show(n) {
            i = Math.max(0, Math.min(images.length - 1, n));
            img.src = images[i].src;
            img.alt = images[i].alt;
            counter.textContent = images.length > 1 ? (i + 1) + ' / ' + images.length : '';
            prev.disabled = i <= 0;
            next.disabled = i >= images.length - 1;
            prev.hidden = next.hidden = images.length < 2;
            zoomTo(1);
        }

        function closeViewer() {
            document.removeEventListener('keydown', onKey, true);
            overlay.remove();
            if (returnFocus && returnFocus.focus) returnFocus.focus({ preventScroll: true });
            if (onClose) onClose(i);
        }

        function onKey(e) {
            var handled = true;
            if (e.key === 'Escape') closeViewer();
            else if (e.key === 'ArrowLeft') show(i - 1);
            else if (e.key === 'ArrowRight') show(i + 1);
            else if (e.key === '+' || e.key === '=') zoomTo(scale * 1.25);
            else if (e.key === '-' || e.key === '_') zoomTo(scale / 1.25);
            else if (e.key === '0') zoomTo(1);
            else if (e.key === 'Tab') { // keep focus inside the dialog
                var f = Array.prototype.filter.call(overlay.querySelectorAll('button'), function (b) { return !b.disabled && !b.hidden; });
                var k = f.indexOf(document.activeElement);
                f[(k + (e.shiftKey ? f.length - 1 : 1)) % f.length].focus();
            }
            else handled = false;
            // Captured and stopped so the app's own shortcuts (Escape, Ctrl+=...) don't also fire.
            if (handled) { e.preventDefault(); e.stopPropagation(); }
        }
        document.addEventListener('keydown', onKey, true);

        overlay.addEventListener('wheel', function (e) {
            e.preventDefault();
            zoomTo(scale * Math.exp(-e.deltaY * (e.ctrlKey ? 0.01 : 0.002)), e.clientX, e.clientY);
        }, { passive: false });

        // Pointers: one pointer pans (when zoomed) or swipes (when not), two pinch.
        var pointers = {};
        var gesture = null;
        var moved = false;
        function pointerList() { return Object.keys(pointers).map(function (k) { return pointers[k]; }); }
        function startGesture() {
            var p = pointerList();
            if (p.length === 1) gesture = { x: p[0].x, y: p[0].y, tx: tx, ty: ty };
            else if (p.length === 2) gesture = { dist: Math.hypot(p[0].x - p[1].x, p[0].y - p[1].y) || 1, scale: scale };
            else gesture = null;
        }
        stage.addEventListener('pointerdown', function (e) {
            if (e.pointerType === 'mouse' && e.button !== 0) return;
            stage.setPointerCapture(e.pointerId);
            pointers[e.pointerId] = { x: e.clientX, y: e.clientY };
            moved = false;
            startGesture();
        });
        stage.addEventListener('pointermove', function (e) {
            if (!pointers[e.pointerId] || !gesture) return;
            pointers[e.pointerId] = { x: e.clientX, y: e.clientY };
            var p = pointerList();
            if (p.length === 2) {
                moved = true;
                var d = Math.hypot(p[0].x - p[1].x, p[0].y - p[1].y);
                zoomTo(gesture.scale * d / gesture.dist, (p[0].x + p[1].x) / 2, (p[0].y + p[1].y) / 2);
                return;
            }
            var dx = p[0].x - gesture.x, dy = p[0].y - gesture.y;
            if (Math.abs(dx) + Math.abs(dy) > 3) moved = true;
            if (scale > 1) {
                tx = gesture.tx + dx;
                ty = gesture.ty + dy;
                apply();
            }
        });
        function endPointer(e) {
            if (!pointers[e.pointerId]) return;
            var last = pointers[e.pointerId];
            var g = gesture;
            delete pointers[e.pointerId];
            // Not zoomed: a horizontal swipe changes image.
            if (g && scale === 1 && pointerList().length === 0 && typeof g.x === 'number') {
                var dx = last.x - g.x;
                if (dx < -60) show(i + 1);
                else if (dx > 60) show(i - 1);
            }
            startGesture();
        }
        stage.addEventListener('pointerup', endPointer);
        stage.addEventListener('pointercancel', endPointer);

        stage.addEventListener('dblclick', function (e) {
            if (scale > 1) zoomTo(1);
            else zoomTo(2.5, e.clientX, e.clientY);
        });
        // A click on the dark backdrop (not the image, not after a drag) closes.
        stage.addEventListener('click', function (e) {
            if (moved) { moved = false; return; }
            if (e.target === stage && scale === 1) closeViewer();
        });

        prev.addEventListener('click', function () { show(i - 1); });
        next.addEventListener('click', function () { show(i + 1); });
        zoomIn.addEventListener('click', function () { zoomTo(scale * 1.25); });
        zoomOut.addEventListener('click', function () { zoomTo(scale / 1.25); });
        zoomLabel.addEventListener('click', function () { zoomTo(1); });
        close.addEventListener('click', closeViewer);

        show(start);
        overlay.focus();
        return { close: closeViewer };
    }

    // The collapsed image list is skipped by the browser's own vertical caret
    // movement, so Up/Down from a neighbouring text block step into it explicitly.
    function enterAdjacentGallery(editor, view, event) {
        var down = event.key === 'ArrowDown';
        if (!down && event.key !== 'ArrowUp') return false;
        if (event.shiftKey || event.altKey || event.ctrlKey || event.metaKey) return false;
        var sel = view.state.selection;
        if (!sel.empty || sel.$from.depth === 0 || !view.endOfTextblock(down ? 'down' : 'up')) return false;
        var edge = down ? sel.$from.after() : sel.$from.before();
        var $edge = view.state.doc.resolve(edge);
        var neighbour = down ? $edge.nodeAfter : $edge.nodeBefore;
        if (!neighbour || neighbour.type.name !== 'codeBlock' || neighbour.attrs.language !== LANGUAGE) return false;
        editor.commands.setTextSelection(down ? edge + 1 : edge - 1);
        return true;
    }

    // Registers the gallery view on an existing TipTap editor. Composes with any
    // codeBlock view already registered (mermaid-block.js), so call it after those.
    function attach(editor) {
        var existing = editor.view.props.nodeViews || {};
        var existingCodeBlock = existing.codeBlock;
        var existingKeyDown = editor.view.props.handleKeyDown;
        editor.view.setProps({
            handleKeyDown: function (view, event) {
                if (existingKeyDown && existingKeyDown(view, event)) return true;
                return enterAdjacentGallery(editor, view, event);
            },
            nodeViews: Object.assign({}, existing, {
                codeBlock: function (node, view, getPos) {
                    if (node.attrs.language === LANGUAGE) return createGalleryView(editor, node, getPos);
                    return existingCodeBlock ? existingCodeBlock(node, view, getPos) : undefined;
                },
            }),
        });
    }

    // If a DOM event target is inside a gallery, returns a function giving that
    // gallery's current document position (positions shift while uploads run).
    function targetOf(domTarget) {
        var el = domTarget && domTarget.closest ? domTarget.closest('.gallery-block') : null;
        var view = el && el.__hexGallery;
        return view && liveViews.indexOf(view) !== -1 ? view.getPos : null;
    }

    // Like targetOf, for the gallery whose image list holds the cursor (or null).
    function selectionTarget(editor) {
        var $from = editor.state.selection.$from;
        if ($from.depth === 0) return null;
        var parent = $from.parent;
        if (parent.type.name !== 'codeBlock' || parent.attrs.language !== LANGUAGE) return null;
        var pos = $from.before();
        for (var i = 0; i < liveViews.length; i++) {
            if (liveViews[i].getPos() === pos) return liveViews[i].getPos;
        }
        return null;
    }

    // Appends images ([{src, alt}]) to the gallery whose position getPos() returns.
    // Returns false if that gallery no longer exists.
    function append(editor, getPos, images) {
        var pos = getPos();
        if (typeof pos !== 'number') return false;
        var node = editor.state.doc.nodeAt(pos);
        if (!node || node.type.name !== 'codeBlock' || node.attrs.language !== LANGUAGE) return false;
        var text = images.map(imageLine).join('\n');
        var existing = node.textContent;
        if (existing.length && !/\n$/.test(existing)) text = '\n' + text;
        // A text node, not a string: TipTap parses strings as HTML, which collapses the newlines.
        // updateSelection: false keeps the cursor where it was, so a drop doesn't open the list.
        editor.chain().insertContentAt(pos + node.nodeSize - 1, { type: 'text', text: text }, { updateSelection: false }).run();
        return true;
    }

    // Inserts a new gallery holding images ([{src, alt}]) at pos (or the cursor).
    function insert(editor, images, pos) {
        var text = (images || []).map(imageLine).join('\n');
        var block = { type: 'codeBlock', attrs: { language: LANGUAGE } };
        if (text) block.content = [{ type: 'text', text: text }];
        var at = typeof pos === 'number' ? pos : editor.state.selection.to;
        editor.chain().focus().insertContentAt(at, block).run();
        // insertContentAt leaves the cursor inside the new block, which would open
        // its image list. Select the block instead so it starts as a carousel.
        var $from = editor.state.selection.$from;
        if ($from.depth > 0 && $from.parent.type.name === 'codeBlock' && $from.parent.attrs.language === LANGUAGE) {
            editor.commands.setNodeSelection($from.before());
        }
    }

    function isActive(editor) {
        return editor.isActive('codeBlock', { language: LANGUAGE });
    }

    window.HexGallery = {
        attach: attach,
        insert: insert,
        append: append,
        targetOf: targetOf,
        selectionTarget: selectionTarget,
        isActive: isActive,
        parse: parse,
        openViewer: openViewer,
    };
})();
