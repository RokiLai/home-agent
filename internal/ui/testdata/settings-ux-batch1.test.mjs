import test from 'node:test';
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { readIndexHTML } from './helpers/assets.mjs';
import { makeEl } from './helpers/dom-mock.mjs';

globalThis.window = { location: { origin: 'http://homeagent.test', hash: '#/settings' }, addEventListener() {} };
globalThis.localStorage = { getItem() { return null; }, setItem() {}, removeItem() {} };

function makeNode(extra = {}) {
  const listeners = new Map();
  const base = makeEl(extra);
  return {
    ...base,
    getAttribute(k) { return this[k] ?? null; },
    addEventListener(type, fn) {
      if (!listeners.has(type)) listeners.set(type, new Set());
      listeners.get(type).add(fn);
    },
    removeEventListener(type, fn) {
      listeners.get(type)?.delete(fn);
    },
    dispatch(type, evt = {}) {
      for (const fn of [...(listeners.get(type) || [])]) {
        fn({ target: this, preventDefault() {}, stopPropagation() {}, ...evt });
      }
    }
  };
}

function setupConfirmModalDOM(extraIds = []) {
  const map = new Map();
  const modalIds = [
    'toast', 'toastMsg', 'eventLogContainer',
    'confirmActionModal', 'confirmModalDialog', 'confirmModalTitle', 'confirmModalMessage',
    'confirmModalDetail', 'confirmModalTypeGroup', 'confirmModalExpectedText', 'confirmModalInput',
    'cancelConfirmModalBtn', 'closeConfirmModalBtn', 'confirmModalSubmitBtn',
    ...extraIds
  ];
  for (const id of modalIds) {
    const el = makeNode({
      id,
      className: id === 'confirmActionModal' ? 'modal-backdrop hidden' : '',
      focus() { this.focused = true; }
    });
    map.set(id, el);
  }
  globalThis.document = {
    body: makeNode({ contains: () => true }),
    activeElement: null,
    getElementById: id => map.get(id) || null,
    querySelector: () => null,
    querySelectorAll: () => []
  };
  return map;
}

test('settings template places serverDomainBindings under network and general only fetches general loaders', async () => {
  const html = await readIndexHTML();
  const secGeneral = html.match(/<div id="settingsSecGeneral"[\s\S]*?(?=<div id="settingsSecAbout")/i)?.[0] || '';
  const secNetwork = html.match(/<div id="settingsSecNetwork"[\s\S]*?(?=<div id="settingsSecUsers")/i)?.[0] || '';
  assert.doesNotMatch(secGeneral, /id="serverDomainBindings"/);
  assert.match(secNetwork, /id="serverDomainBindings"/);
  assert.match(secNetwork, /id="serverDomainBindingExistingRecord"/);

  const requestedUrls = [];
  globalThis.fetch = async (url) => {
    requestedUrls.push(String(url));
    return new Response(JSON.stringify({}), { status: 200 });
  };
  const { parseRoute } = await import('../static/js/router.js');
  const { switchSettingsSection } = await import('../static/js/settings.js');
  const { state } = await import('../static/js/state.js');
  const savedState = { ...state };

  const secGenNode = makeNode({ dataset: { section: 'general', group: 'general' }, className: 'settings-section' });
  const secVerNode = makeNode({ dataset: { section: 'version', group: 'general' }, className: 'settings-section' });
  const secNetNode = makeNode({ dataset: { section: 'network', group: 'network' }, className: 'settings-section' });
  const tabGenNode = makeNode({ dataset: { section: 'general' }, className: 'settings-tab' });
  const tabNetNode = makeNode({ dataset: { section: 'network' }, className: 'settings-tab' });
  const versionRefreshBtn = makeNode({ id: 'versionRefreshBtn' });
  globalThis.document = {
    getElementById: id => (id === 'versionRefreshBtn' ? versionRefreshBtn : null),
    querySelectorAll: sel => {
      if (sel === '.settings-section') return [secVerNode, secGenNode, secNetNode];
      if (sel === '.settings-tab') return [tabGenNode, tabNetNode];
      return [];
    }
  };

  try {
    state.currentUser = { role: 'owner' };
    const rootRoute = parseRoute('#/settings');
    assert.equal(rootRoute.section, 'general');
    switchSettingsSection(rootRoute.section);
    await new Promise(r => setTimeout(r, 15));
    assert.equal(requestedUrls.some(u => u.includes('/domain-bindings') || u.includes('/users') || u.includes('/github')), false, 'opening general settings must not eagerly fetch network or access sections');
    assert.equal(secVerNode.classList.contains('active'), true);
    assert.equal(secGenNode.classList.contains('active'), true);
    assert.equal(secNetNode.classList.contains('active'), false);
  } finally {
    Object.assign(state, savedState);
  }
});

test('non-owner RBAC hides access tab/sections, surfaces readonly hints, and avoids hanging GitHub fetch', async () => {
  const ids = [
    'settingsTabAccess', 'settingsSecUsers', 'settingsSecGithub',
    'serverDomainBindingsReadonlyHint', 'serverDomainBindingCreateForm',
    'serverDomainBindingType', 'serverDomainBindingInput', 'serverDomainBindingTargetInput',
    'serverDomainBindingProxied', 'serverDomainBindingExistingRecord', 'btnCreateServerDomainBinding',
    'fileRetentionDaysInput', 'saveFileSettingsBtn', 'fileSettingsUsage', 'fileSettingsReadonlyHint',
    'githubLoading', 'githubConnected', 'githubDisconnected', 'githubNoPermission',
    'serverDomainBindings', 'serverDomainBindingProvider', 'serverDomainBindingList'
  ];
  const map = new Map(ids.map(id => [id, makeNode({
    id,
    dataset: {},
    className: id.endsWith('Hint') || id === 'githubNoPermission' ? 'hidden' : ''
  })]));
  globalThis.document = {
    getElementById: id => map.get(id) || null,
    querySelector: () => null,
    querySelectorAll: () => []
  };

  const { state } = await import('../static/js/state.js');
  const { updateRBACVisibility } = await import('../static/js/auth.js');
  const { renderFileSettings } = await import('../static/js/files.js');
  const { fetchGitHubStatus } = await import('../static/js/github.js');
  const { loadServerDomainBindings } = await import('../static/js/settings-domain-bindings.js');
  const savedState = { ...state };

  let githubFetchCount = 0;
  globalThis.fetch = async (url) => {
    if (String(url).includes('/github/status')) githubFetchCount++;
    if (String(url).includes('/domain-bindings')) {
      return new Response(JSON.stringify({
        revision: 2,
        provider: { diagnostic: 'ready' },
        bindings: [{ binding_id: 'b1', fqdn: 'h.rokilai.online', config_state: 'enabled', runtime_state: 'synced', revision: 1 }]
      }), { status: 200 });
    }
    return new Response('{}', { status: 200 });
  };

  try {
    state.currentUser = { id: 'u2', username: 'alice', role: 'admin' };
    updateRBACVisibility();
    assert.equal(map.get('settingsTabAccess').classList.contains('hidden'), true);
    assert.equal(map.get('settingsSecGithub').classList.contains('hidden'), true);
    assert.equal(map.get('serverDomainBindingsReadonlyHint').classList.contains('hidden'), false);
    assert.equal(map.get('serverDomainBindingCreateForm').classList.contains('hidden'), true);
    assert.equal(map.get('btnCreateServerDomainBinding').disabled, true);

    renderFileSettings({ retention_days: 7, used_bytes: 0, quota_bytes: 1024, revision: 1 }, state.currentUser);
    assert.equal(map.get('fileRetentionDaysInput').disabled, true);
    assert.equal(map.get('fileSettingsReadonlyHint').classList.contains('hidden'), false);

    await fetchGitHubStatus();
    assert.equal(githubFetchCount, 0);
    assert.equal(map.get('githubLoading').classList.contains('hidden'), true);
    assert.equal(map.get('githubNoPermission').classList.contains('hidden'), false);

    await loadServerDomainBindings();
    assert.doesNotMatch(map.get('serverDomainBindingList').innerHTML, />禁用<\/button>|>删除<\/button>/);
  } finally {
    Object.assign(state, savedState);
  }
});

test('settings confirmations use openConfirmModal across domain bindings, version upgrade, github disconnect, and users', async () => {
  const savedSetTimeout = globalThis.setTimeout;
  globalThis.setTimeout = () => 1;
  const map = setupConfirmModalDOM([
    'serverDomainBindings', 'serverDomainBindingProvider', 'serverDomainBindingList',
    'serverDomainBindingInput', 'serverDomainBindingType', 'serverDomainBindingTargetInput',
    'serverDomainBindingProxied', 'serverDomainBindingExistingRecord', 'btnCreateServerDomainBinding',
    'versionRefreshBtn', 'serverUpgradeBtn', 'serverVersionState',
    'btnGithubDisconnect', 'usersTableBody'
  ]);
  const { state } = await import('../static/js/state.js');
  const { createServerDomainBinding } = await import('../static/js/settings-domain-bindings.js');
  const { initVersionStatusEvents } = await import('../static/js/settings-version.js');
  const { handleDisconnectGitHub } = await import('../static/js/github.js');
  const { handleRoleChange, handleToggleUserStatus } = await import('../static/js/users.js');
  const { closeAllModals, isAnyModalOpen } = await import('../static/js/modals.js');
  const savedState = { ...state };
  const savedConfirm = globalThis.confirm;
  let nativeConfirmCalled = 0;
  globalThis.confirm = () => { nativeConfirmCalled++; return false; };

  const requests = [];
  globalThis.fetch = async (url, opts = {}) => {
    const u = String(url);
    requests.push({ url: u, method: opts.method || 'GET', body: opts.body });
    if (u.includes('/preflight')) return new Response(JSON.stringify({ fqdn: 'nas.rokilai.online', available: true }), { status: 200 });
    if (u.endsWith('/domain-bindings') && opts.method === 'POST') return new Response(JSON.stringify({ binding_id: 'b2' }), { status: 201 });
    return new Response(JSON.stringify({ revision: 3, bindings: [], users: [] }), { status: 200 });
  };

  try {
    state.isAuthenticated = true;
    state.currentUser = { id: 'u1', username: 'owner', role: 'owner' };
    state.usersList = [{ id: 'u2', username: 'alice', role: 'admin', status: 'active' }];
    map.get('serverDomainBindings').dataset.revision = '3';
    map.get('serverDomainBindingType').value = 'AAAA';

    // 1. Domain create cancel vs confirm with existing_record checkbox
    map.get('serverDomainBindingInput').value = 'nas.rokilai.online';
    map.get('serverDomainBindingExistingRecord').checked = true;
    const pDomCancel = createServerDomainBinding();
    await new Promise(r => savedSetTimeout(r, 15));
    assert.equal(isAnyModalOpen(), true);
    map.get('cancelConfirmModalBtn').dispatch('click');
    await pDomCancel;
    assert.equal(requests.some(req => req.url.endsWith('/domain-bindings') && req.method === 'POST'), false);

    requests.length = 0;
    const pDomOk = createServerDomainBinding();
    await new Promise(r => savedSetTimeout(r, 15));
    map.get('confirmModalSubmitBtn').dispatch('click');
    await pDomOk;
    const postReq = requests.find(req => req.url.endsWith('/domain-bindings') && req.method === 'POST');
    assert.ok(postReq);
    assert.equal(JSON.parse(postReq.body).existing_record, true);
    assert.equal(map.get('serverDomainBindingExistingRecord').checked, false);

    // 2. Server upgrade uses confirmActionModal
    initVersionStatusEvents();
    requests.length = 0;
    map.get('serverUpgradeBtn').dispatch('click');
    assert.equal(isAnyModalOpen(), true);
    assert.match(map.get('confirmModalTitle').innerText, /确认升级服务端/);
    map.get('cancelConfirmModalBtn').dispatch('click');
    await new Promise(r => savedSetTimeout(r, 10));
    assert.equal(requests.length, 0);

    // 3. GitHub disconnect cancel -> 0 requests
    const pGhCancel = handleDisconnectGitHub();
    assert.equal(isAnyModalOpen(), true);
    map.get('cancelConfirmModalBtn').dispatch('click');
    await pGhCancel;
    assert.equal(requests.length, 0);

    // 4. Role change cancel reverts select by re-rendering table; status toggle confirm works
    const pRoleCancel = handleRoleChange('u2', 'viewer');
    assert.equal(isAnyModalOpen(), true);
    map.get('cancelConfirmModalBtn').dispatch('click');
    await pRoleCancel;
    assert.equal(requests.length, 0);
    assert.match(map.get('usersTableBody').innerHTML, /alice/);

    const pDisableOk = handleToggleUserStatus('u2', 'active');
    assert.equal(isAnyModalOpen(), true);
    map.get('confirmModalSubmitBtn').dispatch('click');
    await pDisableOk;
    assert.equal(requests[0].url.endsWith('/api/v1/users/u2/disable'), true);
    assert.equal(nativeConfirmCalled, 0);
  } finally {
    globalThis.setTimeout = savedSetTimeout;
    globalThis.confirm = savedConfirm;
    closeAllModals();
    Object.assign(state, savedState);
  }
});

test('no native confirm() calls remain in settings, github, or user modules', async () => {
  for (const rel of [
    '../static/js/settings-version.js',
    '../static/js/settings-domain-bindings.js',
    '../static/js/github.js',
    '../static/js/users.js'
  ]) {
    const src = await readFile(new URL(rel, import.meta.url), 'utf8');
    assert.doesNotMatch(src, /(?:^|[^.\w])(?:window\.)?confirm\s*\(/m, `${rel} must not invoke native confirm()`);
  }
});
