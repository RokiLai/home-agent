import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const UI_ROOT = path.resolve(__dirname, '..');

function collectFiles(dir, exts) {
  const out = [];
  for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
    const full = path.join(dir, entry.name);
    if (entry.isDirectory()) out.push(...collectFiles(full, exts));
    else if (exts.some(ext => entry.name.endsWith(ext))) out.push(full);
  }
  return out;
}

test('No native window.confirm/alert/prompt calls remain outside confirm-modal fallback', () => {
  const jsFiles = collectFiles(path.join(UI_ROOT, 'static/js'), ['.js', '.mjs']);
  const hits = [];
  for (const fp of jsFiles) {
    if (fp.endsWith('confirm-modal.js')) continue;
    const content = fs.readFileSync(fp, 'utf8');
    if (/\b(?:window\.)?(?:confirm|alert|prompt)\s*\(/.test(content)) {
      hits.push(path.relative(UI_ROOT, fp));
    }
  }
  assert.deepEqual(hits, [], `Unexpected native confirm/alert/prompt in: ${hits.join(', ')}`);
});

test('No inline style attributes remain in UI templates or JS modules', () => {
  const files = [
    ...collectFiles(path.join(UI_ROOT, 'templates'), ['.html']),
    ...collectFiles(path.join(UI_ROOT, 'static/js'), ['.js', '.mjs'])
  ];
  const hits = [];
  for (const fp of files) {
    const content = fs.readFileSync(fp, 'utf8');
    if (/\sstyle="[^"]*"/.test(content)) {
      hits.push(path.relative(UI_ROOT, fp));
    }
  }
  assert.deepEqual(hits, [], `Unexpected inline style="..." in: ${hits.join(', ')}`);
});

test('Dashboard actionable link uses valid btn-secondary class and maps command kind + device name', async () => {
  const nodes = new Map();
  const makeEl = (id) => {
    const el = { id, innerHTML: '', textContent: '', innerText: '', classList: { add() {}, remove() {}, toggle() {}, contains() { return false; } } };
    nodes.set(id, el);
    return el;
  };
  ['dashboardDeviceCount', 'dashboardHealthStatsSummary', 'dashboardActionableList', 'dashboardRecentCommandsList'].forEach(makeEl);
  const origDoc = globalThis.document;
  globalThis.document = {
    getElementById: id => nodes.get(id) || null,
    querySelectorAll: () => []
  };
  try {
    const { state } = await import('../static/js/state.js');
    const { renderDashboardFocus } = await import('../static/js/devices/render.js');
    state.devices = [
      { id: 'dev-1', hostname: 'NAS-Host', alias: '家庭存储', health: { status: 'degraded', reasons: [{ summary: '磁盘不足' }] } }
    ];
    state.recentCommands = [
      { id: 'c1', kind: 'sync', device_id: 'dev-1', status: 'running', created_at: new Date().toISOString() }
    ];
    renderDashboardFocus();
    const actionableHTML = nodes.get('dashboardActionableList').innerHTML;
    assert.ok(actionableHTML.includes('btn-secondary'), '查看健康原因 must use btn-secondary');
    assert.ok(!actionableHTML.includes('btn-outline-secondary'), 'must not use undefined btn-outline-secondary');

    const recentHTML = nodes.get('dashboardRecentCommandsList').innerHTML;
    assert.ok(recentHTML.includes('配置同步'), 'dashboard recent commands must map kind to Chinese');
    assert.ok(recentHTML.includes('家庭存储'), 'dashboard recent commands must prefer device alias');
    assert.ok(recentHTML.includes('执行中'), 'running command status must map to 执行中');
  } finally {
    globalThis.document = origDoc;
  }
});

test('Modal manager allows confirmActionModal to stack over an open regular modal and restore it', async () => {
  const makeModal = (id) => {
    const classes = new Set(['hidden']);
    return {
      id,
      classList: {
        add: (...c) => c.forEach(x => classes.add(x)),
        remove: (...c) => c.forEach(x => classes.delete(x)),
        contains: c => classes.has(c)
      }
    };
  };
  const shareModal = makeModal('deviceShareModal');
  const confirmModal = makeModal('confirmActionModal');
  const renameModal = makeModal('renameModal');
  const map = new Map([
    ['deviceShareModal', shareModal],
    ['confirmActionModal', confirmModal],
    ['renameModal', renameModal]
  ]);
  const bodyClasses = new Set();
  const origDoc = globalThis.document;
  globalThis.document = {
    getElementById: id => map.get(id) || null,
    body: {
      classList: {
        add: c => bodyClasses.add(c),
        remove: c => bodyClasses.delete(c),
        contains: c => bodyClasses.has(c)
      },
      contains: () => true
    },
    activeElement: null
  };
  try {
    const { requestOpenModal, requestCloseModal, getActiveModalId, closeAllModals } = await import('../static/js/modals.js');
    closeAllModals();
    assert.equal(requestOpenModal('deviceShareModal'), true);
    assert.equal(getActiveModalId(), 'deviceShareModal');
    assert.equal(requestOpenModal('renameModal'), false, 'two regular modals must remain mutually exclusive');
    assert.equal(requestOpenModal('confirmActionModal'), true, 'confirmActionModal must stack over regular modal');
    assert.equal(getActiveModalId(), 'confirmActionModal');
    requestCloseModal('confirmActionModal');
    assert.equal(getActiveModalId(), 'deviceShareModal', 'closing confirm modal must restore parent modal');
    assert.equal(bodyClasses.has('modal-open'), true, 'body modal-open must stay while parent modal is open');
    requestCloseModal('deviceShareModal');
    assert.equal(getActiveModalId(), null);
    assert.equal(bodyClasses.has('modal-open'), false);
  } finally {
    globalThis.document = origDoc;
  }
});

test('Files page uses content-panel wrapper and SVG icons instead of unicode emoji', () => {
  const opsHTML = fs.readFileSync(path.join(UI_ROOT, 'templates/pages-ops.html'), 'utf8');
  assert.match(opsHTML, /<section id="pageFiles" class="page-view">\s*<div class="content-panel">/);
  const filesJS = fs.readFileSync(path.join(UI_ROOT, 'static/js/files.js'), 'utf8');
  assert.ok(!filesJS.includes('&#128465;'), 'files.js must use SVG icon instead of unicode trash');
  assert.ok(!filesJS.includes('&#128279;'), 'files.js must use SVG icon instead of unicode link');
  assert.ok(filesJS.includes('FILE_ACTION_ICONS'), 'files.js must use unified SVG action icons');
});
