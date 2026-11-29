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
// the block; otherwise the block displays as a carousel.
//
// TODO(v2): click an image to open a full-size lightbox; captions under slides.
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
        viewport.setAttribute('aria-label', 'Image gallery');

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
        var edit = button('gallery-edit', 'Edit image list', 'Edit');
        footer.appendChild(counter);
        footer.appendChild(dots);
        footer.appendChild(edit);

        var empty = document.createElement('div');
        empty.className = 'gallery-empty';
        empty.textContent = 'Empty gallery \u2014 drop images here';

        ui.appendChild(viewport);
        ui.appendChild(prev);
        ui.appendChild(next);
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
            drag = null;
            viewport.classList.remove('is-dragging');
            setIndex(target, true);
        }
        viewport.addEventListener('pointerup', endDrag);
        viewport.addEventListener('pointercancel', endDrag);

        viewport.addEventListener('keydown', function (e) {
            if (e.key === 'ArrowLeft') { setIndex(index - 1, true); e.preventDefault(); }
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
        edit.addEventListener('click', enterEditing);
        empty.addEventListener('mousedown', function (e) { e.preventDefault(); enterEditing(); });

        // The image list is visible only while the selection is inside this block.
        function syncEditing() {
            if (destroyed) return;
            var pos = getPos();
            if (typeof pos !== 'number') return;
            var sel = editor.state.selection;
            var inside = sel.from > pos && sel.to < pos + node.nodeSize;
            dom.classList.toggle('is-editing', inside);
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
        editor.chain().insertContentAt(pos + node.nodeSize - 1, { type: 'text', text: text }).run();
        return true;
    }

    // Inserts a new gallery holding images ([{src, alt}]) at pos (or the cursor).
    function insert(editor, images, pos) {
        var text = (images || []).map(imageLine).join('\n');
        var block = { type: 'codeBlock', attrs: { language: LANGUAGE } };
        if (text) block.content = [{ type: 'text', text: text }];
        var at = typeof pos === 'number' ? pos : editor.state.selection.to;
        editor.chain().focus().insertContentAt(at, block).run();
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
    };
})();
