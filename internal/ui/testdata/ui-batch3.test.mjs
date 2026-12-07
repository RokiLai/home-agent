import test from 'node:test';
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { readStyleCSS } from './helpers/assets.mjs';
import { makeClassList, makeEl } from './helpers/dom-mock.mjs';

test('single files.js module specifier in app.js and style.css defines router-monitor/device variables', async () => {
  const appSource = await readFile(new URL('../static/js/app.js', import.meta.url), 'utf8');
  const settingsSource = await readFile(new URL('../static/js/settings.js', import.meta.url), 'utf8');
  assert.match(appSource, /from '\.\/files\.js';/);
  assert.doesNotMatch(appSource, /files\.js\?v=/);
  assert.match(settingsSource, /from '\.\/files\.js';/);

  const css = await readStyleCSS();
  for (const cssVar of ['--bg-hover:', '--bg-surface:', '--text-main:', '--radius-sm:', '--indigo:']) {
    assert.ok(css.includes(cssVar), `style.css must define ${cssVar}`);
  }
});

test('files.js upload hides progress bar on loadend and sets withCredentials only for same-origin', async () => {
  const progress = makeEl({ id: 'fileUploadProgress' });
  const bar = makeEl({ id: 'fileUploadProgressBar' });
  const text = makeEl({ id: 'fileUploadProgressText' });
  const uploadBtn = makeEl({ id: 'fileUploadBtn' });
  const selection = makeEl({ id: 'fileUploadSelection' });
  const input = makeEl({ id: 'fileUploadInput', files: [{ name: 'test.bin', size: 10 }] });
  const map = new Map([
    ['fileUploadProgress', progress],
    ['fileUploadProgressBar', bar],
    ['fileUploadProgressText', text],
    ['fileUploadBtn', uploadBtn],
    ['fileUploadSelection', selection],
    ['fileUploadInput', input]
  ]);

  globalThis.window = { location: { origin: 'http://homeagent.test' } };
  globalThis.localStorage = { getItem() { return null; } };
  globalThis.document = {
    getElementById: id => map.get(id) || null,
    createElement: tag => makeEl({ tagName: tag.toUpperCase() })
  };

  let createdXHRs = [];
  class MockXHR {
    constructor() {
      this.uploadListeners = new Map();
      this.listeners = new Map();
      this.withCredentials = false;
      this.status = 500;
      this.upload = { addEventListener: (k, fn) => this.uploadListeners.set(k, fn) };
      createdXHRs.push(this);
    }
    open(method, url) { this.method = method; this.url = url; }
    addEventListener(k, fn) { this.listeners.set(k, fn); }
    send() {}
  }
  globalThis.XMLHttpRequest = MockXHR;
  globalThis.FormData = class { append() {} };

  const { state } = await import('../static/js/state.js');
  const { renderFileList, uploadSelectedFile } = await import('../static/js/files.js');
  renderFileList({ files: [], quota_bytes: 1024, used_bytes: 0, reserved_bytes: 0 });

  state.serverHost = '';
  uploadSelectedFile();
  assert.equal(createdXHRs.at(-1).withCredentials, true);
  assert.equal(progress.classList.contains('hidden'), false);
  await createdXHRs.at(-1).listeners.get('loadend')();
  assert.equal(progress.classList.contains('hidden'), true);
  assert.equal(bar.style.width, '0%');
  assert.equal(text.innerText, '');

  state.serverHost = 'https://other.example.com';
  uploadSelectedFile();
  assert.equal(createdXHRs.at(-1).withCredentials, false);
  await createdXHRs.at(-1).listeners.get('loadend')();
  state.serverHost = '';
});

test('window.copyToClipboard is exposed and parseRoute survives malformed percent hash', async () => {
  globalThis.window = { location: { origin: 'http://homeagent.test', hash: '' }, addEventListener() {} };
  globalThis.localStorage = { getItem() { return null; } };
  globalThis.document = { getElementById: () => null, querySelectorAll: () => [] };

  const utils = await import('../static/js/utils.js?copytest');
  assert.equal(typeof globalThis.window.copyToClipboard, 'function');
  assert.equal(globalThis.window.copyToClipboard, utils.copyToClipboard);

  const { parseRoute } = await import('../static/js/router.js');
  assert.doesNotThrow(() => parseRoute('#/devices/%E0%A4%A/overview'));
  const route = parseRoute('#/devices/%E0%A4%A/network');
  assert.equal(route.page, 'deviceDetail');
  assert.equal(route.deviceId, '%E0%A4%A');
  assert.equal(route.section, 'network');
});

test('Viewer RBAC retains #savePasswordBtn while hiding/disabling onboarding/settings write controls', async () => {
  const ids = [
    'btnUpgradeAll', 'btnSyncAll', 'btnRefreshClaimToken', 'settingsSaveBtn', 'settingsClearBtn',
    'savePasswordBtn', 'settingsTabUsers', 'settingsSecUsers', 'adminRoleBadge', 'navRouterMonitor'
  ];
  const map = new Map(ids.map(id => [id, makeEl({ id })]));
  map.get('settingsSecUsers').classList.add('active');

  globalThis.window = { location: { origin: 'http://homeagent.test', hash: '' } };
  globalThis.localStorage = { getItem() { return null; } };
  globalThis.document = {
    getElementById: id => map.get(id) || null,
    querySelector: sel => (sel.startsWith('#') ? map.get(sel.slice(1)) || null : null),
    querySelectorAll: () => []
  };

  const { state } = await import('../static/js/state.js');
  const { updateRBACVisibility } = await import('../static/js/auth.js');

  state.currentUser = { id: 'v1', username: 'viewer', role: 'viewer', permissions: [] };
  updateRBACVisibility();

  const savePwd = map.get('savePasswordBtn');
  assert.equal(savePwd.classList.contains('hidden-viewer'), false);
  assert.equal(savePwd.disabled, false);

  for (const hiddenId of ['btnUpgradeAll', 'btnSyncAll', 'btnRefreshClaimToken', 'settingsSaveBtn', 'settingsClearBtn']) {
    const el = map.get(hiddenId);
    assert.equal(el.classList.contains('hidden-viewer'), true, `${hiddenId} must be hidden for Viewer`);
    assert.equal(el.getAttribute?.('disabled') ?? el.disabled, 'true', `${hiddenId} must be disabled for Viewer`);
  }
  assert.equal(map.get('settingsSecUsers').classList.contains('hidden'), true);
  assert.equal(map.get('settingsSecUsers').classList.contains('active'), false);
});
