import test from 'node:test';
import assert from 'node:assert/strict';
import { readIndexHTML } from './helpers/assets.mjs';
import { makeEl } from './helpers/dom-mock.mjs';

globalThis.window = { location: { origin: 'http://homeagent.test', hash: '#/devices' }, addEventListener() {} };
globalThis.localStorage = { getItem() { return null; }, setItem() {}, removeItem() {} };

function makeInteractive(extra = {}) {
  const listeners = new Map();
  const base = makeEl(extra);
  return {
    ...base,
    addEventListener(type, fn) {
      if (!listeners.has(type)) listeners.set(type, new Set());
      listeners.get(type).add(fn);
    },
    dispatch(type, evt = {}) {
      for (const fn of [...(listeners.get(type) || [])]) {
        fn({ target: this, stopPropagation() {}, preventDefault() {}, ...evt });
      }
    }
  };
}

test('retires dashboard/stats-grid, defaults adminMain to devices, and updates filter counts + config hash', async () => {
  const html = await readIndexHTML();

  assert.doesNotMatch(html, /id="pageDashboard"/);
  assert.doesNotMatch(html, /class="stats-grid"/);
  assert.match(html, /id="adminMain"[^>]*data-page="devices"/);
  assert.match(html, /id="settingsSecAbout"[\s\S]*?服务端配置 Hash[\s\S]*?id="statLatestVersion"/);

  const ids = [
    'statLatestVersion', 'deviceListCount', 'navDeviceBadge',
    'filterCountAll', 'filterCountHealthy', 'filterCountDegraded', 'filterCountOffline'
  ];
  const map = new Map(ids.map(id => [id, makeInteractive({ id })]));
  globalThis.document = { getElementById: id => map.get(id) || null, querySelectorAll: () => [] };

  const { state } = await import('../static/js/state.js');
  const { updateStats } = await import('../static/js/devices/render.js');
  const savedState = { ...state };
  try {
    state.devices = [
      { id: 'd1', sync_status: 'synced', health: { status: 'healthy' } },
      { id: 'd2', sync_status: 'synced', health: { status: 'offline' } },
      { id: 'd3', sync_status: 'pending', health: { status: 'degraded' } }
    ];
    state.serverHash = '1234567890abcdef';
    updateStats();

    assert.equal(map.get('statLatestVersion').innerText, '12345678');
    assert.equal(map.get('deviceListCount').innerText, '3 台设备');
    assert.equal(map.get('navDeviceBadge').innerText, 3);
    assert.equal(map.get('filterCountAll').textContent, '3');
    assert.equal(map.get('filterCountHealthy').textContent, '1');
    assert.equal(map.get('filterCountDegraded').textContent, '1');
    assert.equal(map.get('filterCountOffline').textContent, '1');
  } finally {
    Object.assign(state, savedState);
  }
});

test('devices landing shows onboarding CTA on empty fleet and avoids eager token minting for existing fleets', async () => {
  const deviceContainer = makeInteractive({ id: 'deviceContainer' });
  const searchInput = makeInteractive({ id: 'deviceSearchInput', value: '' });
  const map = new Map([
    ['deviceContainer', deviceContainer],
    ['deviceSearchInput', searchInput]
  ]);
  globalThis.document = {
    getElementById: id => map.get(id) || null,
    querySelector: () => null,
    querySelectorAll: () => []
  };

  let tokenCalls = 0;
  globalThis.fetch = async (url) => {
    if (url.endsWith('/api/v1/enrollment-tokens')) tokenCalls++;
    return new Response(JSON.stringify({ devices: [{ id: 'd1', hostname: 'n1', addresses: [] }], server_hash: 'abc' }), { status: 200 });
  };

  const { state } = await import('../static/js/state.js');
  const { fetchDevices } = await import('../static/js/devices/actions.js');
  const { renderDevices } = await import('../static/js/devices/render.js');
  const savedState = { ...state };
  try {
    state.isAuthenticated = true;
    state.currentPage = 'devices';
    state.currentUser = { role: 'owner' };
    state.currentFilter = 'all';
    await fetchDevices();
    assert.equal(tokenCalls, 0, 'existing fleet on devices landing must not eagerly mint enrollment tokens');

    state.devices = [];
    renderDevices();
    assert.match(deviceContainer.innerHTML, /还没有接入任何设备/);
    assert.match(deviceContainer.innerHTML, /接入第一台设备/);

    state.devices = [{ id: 'd1', hostname: 'n1', addresses: [], health: { status: 'healthy' } }];
    searchInput.value = 'no-match';
    renderDevices();
    assert.match(deviceContainer.innerHTML, /没有找到匹配的设备/);
  } finally {
    Object.assign(state, savedState);
  }
});

test('slim cards omit secondary rows while consolidated overview and network detail tabs render metadata and controls', async () => {
  const { state } = await import('../static/js/state.js');
  const { createDeviceCardHTML, renderDeviceDetailView, refreshRelativeTimeElements } = await import('../static/js/devices/render.js');
  const savedState = { ...state };
  const originalNow = Date.now;

  const dev = {
    id: 'dev-slim-1',
    hostname: 'nas.local',
    alias: '家庭 NAS',
    os: 'linux',
    arch: 'arm64',
    mac: 'aa:bb:cc:dd:ee:ff',
    agent_version: 'v0.6.36',
    owner_username: 'roki',
    applied_hash: 'abcdef1234567890',
    sync_updated_at: '2026-01-01T11:58:00Z',
    github_sync_enabled: true,
    github_status: 'synced',
    addresses: ['192.168.1.50', '240e:390::1'],
    ddns_domain: 'nas.rokilai.online',
    ddns_ignore_router_prefix: true,
    connected: true,
    sync_status: 'synced',
    health: { status: 'healthy', reasons: [] }
  };

  const cardHTML = createDeviceCardHTML(dev);
  assert.doesNotMatch(cardHTML, /物理 MAC/);
  assert.doesNotMatch(cardHTML, /同步 Hash/);
  assert.doesNotMatch(cardHTML, /归属账号/);
  assert.doesNotMatch(cardHTML, /GitHub 凭据同步/);
  assert.doesNotMatch(cardHTML, /上次同步/);
  assert.match(cardHTML, /Linux • arm64/);
  assert.match(cardHTML, /v0\.6\.36/);

  const container = makeInteractive({ id: 'deviceDetailContainer' });
  const titleEl = makeInteractive({ id: 'deviceDetailTitle' });
  const badgeEl = makeInteractive({ id: 'deviceDetailBadge' });
  const ghCheck = makeInteractive({ className: 'gh-sync-check', dataset: { id: dev.id }, checked: true });
  container.querySelectorAll = sel => (sel === '.gh-sync-check' ? [ghCheck] : []);
  const syncNode = { dataset: { syncUpdatedAt: '2026-01-01T11:58:00Z' }, textContent: '2 分钟前' };

  globalThis.document = {
    getElementById: id => ({ deviceDetailContainer: container, deviceDetailTitle: titleEl, deviceDetailBadge: badgeEl }[id] || null),
    querySelectorAll: sel => (sel === '.device-last-sync[data-sync-updated-at]' ? [syncNode] : []),
    activeElement: null
  };

  Date.now = () => Date.parse('2026-01-01T12:00:00Z');
  try {
    state.devices = [dev];
    state.currentUser = { id: 'u1', username: 'roki', role: 'owner' };

    renderDeviceDetailView(dev.id, 'overview');
    assert.match(container.innerHTML, /同步 Hash/);
    assert.match(container.innerHTML, /abcdef12/);
    assert.match(container.innerHTML, /上次同步/);
    assert.match(container.innerHTML, /归属账号/);

    let bindingLoadedFor = '';
    globalThis.window.loadDeviceDomainBindings = id => { bindingLoadedFor = id; };
    renderDeviceDetailView(dev.id, 'network');
    assert.match(container.innerHTML, /deviceDomainBindings/, 'network tab must render DDNS domain bindings');
    assert.match(container.innerHTML, /deviceDDNSIgnoreRouterPrefix/);
    assert.match(container.innerHTML, /GitHub 凭据同步/);
    assert.match(container.innerHTML, /gh-sync-check/);
    assert.equal(ghCheck.dataset.ghBound, 'true');
    assert.equal(bindingLoadedFor, dev.id);

    Date.now = () => Date.parse('2026-01-01T12:01:00Z');
    assert.equal(refreshRelativeTimeElements(globalThis.document), 1);
    assert.equal(syncNode.textContent, '3 分钟前');
  } finally {
    delete globalThis.window.loadDeviceDomainBindings;
    Date.now = originalNow;
    Object.assign(state, savedState);
  }
});

test('header user menu and batch actions menu toggle, close cleanly, and respect viewer RBAC', async () => {
  const userToggle = makeInteractive({ id: 'userMenuToggleBtn' });
  const userMenu = makeInteractive({ id: 'userProfileMenu', className: 'header-dropdown-menu user-profile-menu' });
  const batchToggle = makeInteractive({ id: 'batchActionsToggleBtn' });
  const batchMenu = makeInteractive({ id: 'batchActionsMenu', className: 'header-dropdown-menu batch-actions-menu' });
  const btnAddDevice = makeInteractive({ id: 'btnAddDevice' });
  const btnSyncAll = makeInteractive({ id: 'btnSyncAll' });
  const btnUpgradeAll = makeInteractive({ id: 'btnUpgradeAll' });
  const avatarInitial = makeInteractive({ id: 'userAvatarInitial' });
  const userMenuName = makeInteractive({ id: 'userMenuUsername' });
  const adminUsername = makeInteractive({ id: 'adminUsernameDisplay' });
  const adminRoleBadge = makeInteractive({ id: 'adminRoleBadge' });

  const map = new Map([
    ['userMenuToggleBtn', userToggle],
    ['userProfileMenu', userMenu],
    ['batchActionsToggleBtn', batchToggle],
    ['batchActionsMenu', batchMenu],
    ['btnAddDevice', btnAddDevice],
    ['btnSyncAll', btnSyncAll],
    ['btnUpgradeAll', btnUpgradeAll],
    ['userAvatarInitial', avatarInitial],
    ['userMenuUsername', userMenuName],
    ['adminUsernameDisplay', adminUsername],
    ['adminRoleBadge', adminRoleBadge]
  ]);
  globalThis.document = {
    readyState: 'loading',
    getElementById: id => map.get(id) || null,
    querySelector: sel => (sel.startsWith('#') ? map.get(sel.slice(1)) || null : null),
    querySelectorAll: sel => {
      if (sel.includes('.header-dropdown-menu.is-open')) return [userMenu, batchMenu].filter(m => m.classList.contains('is-open'));
      if (sel.includes('#userMenuToggleBtn')) return [userToggle, batchToggle].filter(b => b['aria-expanded'] === 'true');
      return [];
    },
    addEventListener() {}
  };

  const { bindEventListeners } = await import('../static/js/app.js');
  const { closeAllDropdowns } = await import('../static/js/modals.js');
  const { checkAuthStatus, updateRBACVisibility } = await import('../static/js/auth.js');
  const { state } = await import('../static/js/state.js');
  const savedState = { ...state };

  try {
    bindEventListeners();
    globalThis.fetch = async () => new Response(JSON.stringify({ user_id: 'u-v', username: 'roki', role: 'viewer', permissions: [] }), { status: 200 });
    await checkAuthStatus();

    assert.equal(avatarInitial.innerText, 'R');
    assert.equal(userMenuName.innerText, 'roki');
    assert.equal(adminUsername.innerText, 'roki');
    assert.equal(batchToggle.classList.contains('hidden-viewer'), false, 'batch menu toggle remains openable so viewers can export SSH config');
    assert.equal(btnAddDevice.classList.contains('hidden-viewer'), true);
    assert.equal(btnSyncAll.classList.contains('hidden-viewer'), true);
    assert.equal(btnUpgradeAll.classList.contains('hidden-viewer'), true);

    userToggle.dispatch('click');
    assert.equal(userMenu.classList.contains('is-open'), true);
    assert.equal(userToggle['aria-expanded'], 'true');

    batchToggle.dispatch('click');
    assert.equal(userMenu.classList.contains('is-open'), false);
    assert.equal(batchMenu.classList.contains('is-open'), true);

    closeAllDropdowns();
    assert.equal(batchMenu.classList.contains('is-open'), false);
    assert.equal(batchToggle['aria-expanded'], 'false');

    state.currentUser.role = 'owner';
    updateRBACVisibility();
    assert.equal(btnAddDevice.classList.contains('hidden-viewer'), false);
    assert.equal(btnSyncAll.classList.contains('hidden-viewer'), false);
    assert.equal(btnUpgradeAll.classList.contains('hidden-viewer'), false);
  } finally {
    Object.assign(state, savedState);
  }
});
