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

test('commands table maps device alias, Chinese command kind, and status cleanly', async () => {
  const nodes = new Map();
  const makeEl = (id) => {
    const el = { id, innerHTML: '', textContent: '', innerText: '', classList: { add() {}, remove() {}, toggle() {}, contains() { return false; } } };
    nodes.set(id, el);
    return el;
  };
  ['commandsTableBody', 'commandCount'].forEach(makeEl);
  const origDoc = globalThis.document;
  const origFetch = globalThis.fetch;
  globalThis.document = {
    getElementById: id => nodes.get(id) || null,
    querySelectorAll: () => []
  };
  globalThis.fetch = async () => new Response(JSON.stringify({
    commands: [{ id: 'c1', kind: 'sync', device_id: 'dev-1', status: 'running', created_at: new Date().toISOString() }]
  }), { status: 200 });
  try {
    const { state } = await import('../static/js/state.js');
    const { fetchCommands } = await import('../static/js/commands.js');
    state.devices = [
      { id: 'dev-1', hostname: 'NAS-Host', alias: '家庭存储', health: { status: 'degraded', reasons: [{ summary: '磁盘不足' }] } }
    ];
    await fetchCommands();
    const tbodyHTML = nodes.get('commandsTableBody').innerHTML;
    assert.ok(tbodyHTML.includes('配置同步'), 'commands table must map kind to Chinese');
    assert.ok(tbodyHTML.includes('家庭存储'), 'commands table must prefer device alias');
    assert.ok(tbodyHTML.includes('执行中'), 'running command status must map to 执行中');
  } finally {
    globalThis.document = origDoc;
    globalThis.fetch = origFetch;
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

test('Online devices keep clean SSH + more menu (including rename & wake); offline devices keep wake primary action', async () => {
  const { state } = await import('../static/js/state.js');
  const { createDeviceCardHTML } = await import('../static/js/devices/render-card.js');
  const { createDeviceTableHTML } = await import('../static/js/devices/render-table.js');
  const savedWaking = new Set(state.wakingDevices);

  const onlineDev = {
    id: 'dev-online',
    hostname: 'macmini.lan',
    mac: 'aa:bb:cc:dd:ee:01',
    os: 'darwin',
    arch: 'arm64',
    addresses: ['192.168.1.10'],
    connected: true,
    sync_status: 'synced',
    health: { status: 'healthy', reasons: [] }
  };
  const offlineDev = {
    id: 'dev-offline',
    hostname: 'nas.lan',
    mac: 'aa:bb:cc:dd:ee:02',
    os: 'linux',
    arch: 'amd64',
    addresses: ['192.168.1.20'],
    connected: false,
    sync_status: 'pending',
    health: { status: 'offline', reasons: [] }
  };

  try {
    state.wakingDevices.clear();
    for (const [label, renderHTML] of [
      ['card', d => createDeviceCardHTML(d)],
      ['table', d => createDeviceTableHTML([d])]
    ]) {
      const onlineHTML = renderHTML(onlineDev);
      const onlineBeforeDropdown = onlineHTML.slice(0, onlineHTML.indexOf('class="dropdown-wrapper"'));
      const onlineDropdown = onlineHTML.slice(onlineHTML.indexOf('class="device-dropdown-menu'));
      assert.doesNotMatch(onlineBeforeDropdown, /btn-card-detail/, `${label} online primary action must omit redundant .btn-card-detail`);
      assert.doesNotMatch(onlineBeforeDropdown, /btn-wake-device/, `${label} online primary action must omit standalone .btn-wake-device`);
      assert.match(onlineDropdown, /btn-menu-rename/, `${label} dropdown must include .btn-menu-rename`);
      assert.match(onlineDropdown, /class="dropdown-item btn-wake-device btn-menu-wake is-online/, `${label} online dropdown must include .btn-menu-wake`);
      assert.match(onlineDropdown, /发送 WOL 唤醒/);

      const offlineHTML = renderHTML(offlineDev);
      const offlineBeforeDropdown = offlineHTML.slice(0, offlineHTML.indexOf('class="dropdown-wrapper"'));
      const offlineDropdown = offlineHTML.slice(offlineHTML.indexOf('class="device-dropdown-menu'));
      assert.match(offlineBeforeDropdown, /class="btn-wake-device is-offline/, `${label} offline primary action must be .btn-wake-device.is-offline`);
      assert.doesNotMatch(offlineBeforeDropdown, /btn-card-detail/, `${label} offline primary action must omit .btn-card-detail`);
      assert.doesNotMatch(offlineDropdown, /btn-menu-wake/, `${label} offline dropdown must not duplicate wake action`);
    }

    state.wakingDevices.add(onlineDev.id);
    const wakingCardHTML = createDeviceCardHTML(onlineDev);
    const wakingTableHTML = createDeviceTableHTML([onlineDev]);
    assert.match(wakingCardHTML, /正在发送唤醒\.\.\./);
    assert.match(wakingTableHTML, /正在发送唤醒\.\.\./);
  } finally {
    state.wakingDevices = savedWaking;
  }

  const tokensCSS = fs.readFileSync(path.join(UI_ROOT, 'static/css/01-tokens.css'), 'utf8');
  assert.match(tokensCSS, /color-scheme:\s*light;/);
  assert.match(tokensCSS, /\[data-theme="dark"\][\s\S]*?color-scheme:\s*dark;/);
  const devicesCSS = fs.readFileSync(path.join(UI_ROOT, 'static/css/03-devices.css'), 'utf8');
  assert.match(devicesCSS, /\.device-dropdown-menu\.open-down\s*\{/);
  assert.match(devicesCSS, /scrollbar-width:\s*thin;/);
  assert.match(devicesCSS, /\.device-dropdown-menu \.dropdown-item\.btn-menu-wake/);
});
