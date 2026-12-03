'use strict';

const { test, after } = require('node:test');
const assert = require('node:assert');
const h = require('./harness');

after(h.closeBrowser);

// The backend reports a publish conflict as a PublishConflictError. Over Wails
// it arrives as 'PUBLISH_CONFLICT:{json}' (over the daemon, an HTTP 409 with
// {conflict}); HexAPI.call parses either form onto e.conflict.
const CONFLICT = 'PUBLISH_CONFLICT:' + JSON.stringify({
    documentId: 'd1',
    remoteModifiedAt: '2026-09-24T15:12:00Z',
    lastModifyingUser: 'Sam Rivera',
    remoteContent: '# Q4 Roadmap\n\nSam wrote this.\n',
});

async function editAndPublish(page, conflict) {
    await h.openWorkspace(page);
    await h.openPage(page, 'Q4 Roadmap');
    await page.click('#editor .ProseMirror p');
    await page.keyboard.press('End');
    await page.keyboard.type(' Mine.');
    await page.evaluate((c) => {
        window.__S.fail.PublishDocument = c;
        window.__S.remoteContent = { d1: '# Q4 Roadmap\n\nSam wrote this.\n' };
    }, conflict || CONFLICT);
    await page.click('#btn-publish');
    await page.waitForSelector('#conflict-modal:not(.hidden)');
}

test('conflict dialog names who changed the page, shows both versions and offers three choices', async () => {
    const page = await h.open(h.standardSeed());
    await editAndPublish(page);
    const meta = await page.textContent('#conflict-meta');
    assert.match(meta, /^Sam Rivera published a newer version of “Q4 Roadmap”/);
    assert.match(meta, /Publishing now would replace their text/);
    assert.match(await page.textContent('#conflict-local-content'), /Mine\./);
    assert.match(await page.textContent('#conflict-remote-content'), /Sam wrote this\./);
    const labels = await page.$$eval('#conflict-modal .conflict-actions button', (bs) => bs.map((b) => b.id));
    assert.deepStrictEqual(labels, ['btn-conflict-cancel', 'btn-conflict-pull', 'btn-conflict-both', 'btn-conflict-overwrite']);
    assert.strictEqual(await page.evaluate(() => document.activeElement.id), 'btn-conflict-cancel', 'Cancel is focused first');

    await page.keyboard.press('Escape');
    await page.waitForSelector('#conflict-modal.hidden', { state: 'attached' });
    assert.match(await page.textContent('#editor .ProseMirror'), /Mine\./, 'cancel keeps my edits');
    assert.strictEqual((await h.calls(page, 'ForcePublishDocument')).length, 0);
});

test('the older ERR_CONFLICT form still opens the conflict dialog', async () => {
    const page = await h.open(h.standardSeed());
    await editAndPublish(page, 'ERR_CONFLICT: {"by":"Sam Rivera","at":"2026-09-24T15:12:00Z"}');
    assert.match(await page.textContent('#conflict-meta'), /^Sam Rivera published a newer version/);
    assert.strictEqual(await page.textContent('#conflict-remote-content'), '(Preview not available)');
});

test('Overwrite theirs force-publishes', async () => {
    const page = await h.open(h.standardSeed());
    await editAndPublish(page);
    await page.click('#btn-conflict-overwrite');
    await page.waitForFunction(() => document.getElementById('save-status').textContent === 'Published · up to date');
    assert.strictEqual((await h.calls(page, 'ForcePublishDocument')).length, 1);
    await page.waitForSelector('.toast:has-text("still in Version History")');
    assert.ok(await page.isHidden('#conflict-modal'));
});

test('Load theirs asks again, then replaces the editor text', async () => {
    const page = await h.open(h.standardSeed());
    await editAndPublish(page);
    await page.click('#btn-conflict-pull');
    await page.waitForFunction(() => document.getElementById('confirm-title').textContent === 'Discard your unpublished edits?');
    await page.click('#confirm-ok');
    await page.waitForFunction(() => document.querySelector('#editor .ProseMirror').textContent.includes('Sam wrote this.'));
    assert.doesNotMatch(await page.textContent('#editor .ProseMirror'), /Mine\./);
    assert.strictEqual(await page.textContent('#save-status'), 'Published · up to date');
    assert.strictEqual((await h.calls(page, 'DiscardDraftAndPull')).length, 1);
    assert.ok(await page.isHidden('#conflict-modal'));
});

test('Load theirs can be backed out of at the second step', async () => {
    const page = await h.open(h.standardSeed());
    await editAndPublish(page);
    await page.click('#btn-conflict-pull');
    await page.waitForFunction(() => document.getElementById('confirm-title').textContent === 'Discard your unpublished edits?');
    await page.click('#confirm-cancel');
    await page.waitForTimeout(100);
    assert.strictEqual((await h.calls(page, 'DiscardDraftAndPull')).length, 0);
    assert.match(await page.textContent('#editor .ProseMirror'), /Mine\./);
    assert.ok(await page.isVisible('#conflict-modal'), 'the conflict dialog stays open to choose again');
});

test('Keep both creates "(my version)" and loads theirs into the original', async () => {
    const page = await h.open(h.standardSeed());
    await editAndPublish(page);
    await page.click('#btn-conflict-both');
    await page.waitForSelector('.tree-item:has-text("Q4 Roadmap (my version)")');
    await page.waitForFunction(() => document.querySelector('#editor .ProseMirror').textContent.includes('Sam wrote this.'));
    const copy = await page.evaluate(() => Object.values(window.__S.docs).find((d) => d.title === 'Q4 Roadmap (my version)'));
    assert.match(copy.content, /Mine\./);
    await page.click('.toast:has-text("my version") .toast-action');
    await page.waitForFunction(() => document.getElementById('doc-title').value === 'Q4 Roadmap (my version)');
});
