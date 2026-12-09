import test from 'node:test';
import assert from 'node:assert/strict';
import { readIndexHTML, readStyleCSS } from './helpers/assets.mjs';
import { makeEl } from './helpers/dom-mock.mjs';

globalThis.window = { location: { origin: 'http://homeagent.test', hash: '#/dashboard' }, addEventListener() {} };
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

test('stats-grid scopes to dashboard, aligns pending KPI with health status, and puts config hash in About', async () => {
  const html = await readIndexHTML();
  const css = await readStyleCSS();

  assert.match(css, /#adminMain:not\(\[data-page="dashboard"\]\)\s+\.stats-grid[\s\S]*display:\s*none/);
  assert.match(html, /id="adminMain"[^>]*data-page="dashboard"/);
  assert.match(html, /id="statHealthyDevices"/);
  assert.match(html, /id="settingsSecAbout"[\s\S]*?服务端配置 Hash[\s\S]*?id="statLatestVersion"/);
  const statsSection = html.match(/<section class="stats-grid">([\s\S]*?)<\/section>/)?.[1] || '';
  assert.doesNotMatch(statsSection, /statLatestVersion/);

  const ids = [
    'statTotalDevices', 'statHealthyDevices', 'statPendingDevices', 'statSyncedDevices', 'statLatestVersion',
    'deviceListCount', 'dashboardDeviceCount', 'navDeviceBadge',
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

    assert.equal(map.get('statTotalDevices').innerText, 3);
    assert.equal(map.get('statHealthyDevices').innerText, 1);
    assert.equal(map.get('statPendingDevices').innerText, 2, 'pending KPI must reflect degraded + offline, not total - synced');
    assert.equal(map.get('statSyncedDevices').innerText, 2);
    assert.equal(map.get('statLatestVersion').innerText, '12345678');
    assert.equal(map.get('filterCountAll').textContent, '3');
    assert.equal(map.get('filterCountHealthy').textContent, '1');
    assert.equal(map.get('filterCountDegraded').textContent, '1');
    assert.equal(map.get('filterCountOffline').textContent, '1');
  } finally {
    Object.assign(state, savedState);
  }
});

test('dashboard onboarding collapses for existing fleets, skips eager token minting, and removes INIT log placeholder', async () => {
  const html = await readIndexHTML();
  assert.doesNotMatch(html, /00:00:00/);
  assert.doesNotMatch(html, /badge-info">INIT</);
  assert.match(html, /class="log-empty-state/);

  const commandWrap = makeInteractive({ id: 'dashboardOnboardingCommandWrap', className: 'hidden' });
  const toggleBtn = makeInteractive({ id: 'btnToggleDashboardCommand' });
  const logContainer = makeInteractive({ id: 'eventLogContainer' });
  const emptyNode = makeInteractive({ className: 'log-empty-state' });
  let removedEmpty = false;
  logContainer.querySelector = sel => (sel === '.log-empty-state' && !removedEmpty ? emptyNode : null);
  logContainer.removeChild = node => { if (node === emptyNode) removedEmpty = true; };

  const map = new Map([
    ['dashboardOnboardingCommandWrap', commandWrap],
    ['btnToggleDashboardCommand', toggleBtn],
    ['eventLogContainer', logContainer],
    ['dashboardDeviceSummary', makeInteractive({ id: 'dashboardDeviceSummary', style: { display: 'none' } })],
    ['deviceContainer', makeInteractive({ id: 'deviceContainer' })],
    ['deviceSearchInput', makeInteractive({ id: 'deviceSearchInput' })]
  ]);
  globalThis.document = {
    getElementById: id => map.get(id) || null,
    createElement: tag => makeInteractive({ tagName: tag.toUpperCase() }),
    querySelectorAll: () => []
  };

  let tokenCalls = 0;
  globalThis.fetch = async (url) => {
    if (url.endsWith('/api/v1/enrollment-tokens')) tokenCalls++;
    return new Response(JSON.stringify({ devices: [{ id: 'd1', hostname: 'n1', addresses: [] }], server_hash: 'abc' }), { status: 200 });
  };

  const { state } = await import('../static/js/state.js');
  const { fetchDevices } = await import('../static/js/devices/actions.js');
  const { syncDashboardOnboardingVisibility } = await import('../static/js/devices/render.js');
  const { addLog } = await import('../static/js/utils.js');
  const savedState = { ...state };
  try {
    state.isAuthenticated = true;
    state.currentPage = 'dashboard';
    state.currentClaimToken = '';
    state.dashboardOnboardingExpanded = false;
    await fetchDevices();
    assert.equal(tokenCalls, 0, 'existing fleet on dashboard must not eagerly mint enrollment tokens');
    assert.equal(commandWrap.classList.contains('hidden'), true);
    assert.equal(toggleBtn.classList.contains('hidden'), false);
    assert.equal(toggleBtn.textContent, '显示快捷命令');

    state.devices = [];
    syncDashboardOnboardingVisibility();
    assert.equal(commandWrap.classList.contains('hidden'), false, 'empty fleet expands quick install command automatically');
    assert.equal(toggleBtn.classList.contains('hidden'), true);

    addLog('info', '真实事件');
    assert.equal(removedEmpty, true, 'addLog must remove empty log placeholder');
  } finally {
    Object.assign(state, savedState);
  }
});

test('slim cards omit secondary rows while detail tabs show sync metadata, GitHub toggle, and network DDNS bindings', async () => {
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

    renderDeviceDetailView(dev.id, 'health');
    assert.doesNotMatch(container.innerHTML, /deviceDomainBindings/, 'health tab must not render DDNS domain bindings');

    let bindingLoadedFor = '';
    globalThis.window.loadDeviceDomainBindings = id => { bindingLoadedFor = id; };
    renderDeviceDetailView(dev.id, 'network');
    assert.match(container.innerHTML, /deviceDomainBindings/, 'network tab must render DDNS domain bindings');
    assert.match(container.innerHTML, /deviceDDNSIgnoreRouterPrefix/);
    assert.equal(bindingLoadedFor, dev.id);

    renderDeviceDetailView(dev.id, 'ssh');
    assert.match(container.innerHTML, /GitHub 凭据同步/);
    assert.match(container.innerHTML, /gh-sync-check/);
    assert.equal(ghCheck.dataset.ghBound, 'true');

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
  const avatarInitial = makeInteractive({ id: 'userAvatarInitial' });
  const userMenuName = makeInteractive({ id: 'userMenuUsername' });
  const adminUsername = makeInteractive({ id: 'adminUsernameDisplay' });
  const adminRoleBadge = makeInteractive({ id: 'adminRoleBadge' });

  const map = new Map([
    ['userMenuToggleBtn', userToggle],
    ['userProfileMenu', userMenu],
    ['batchActionsToggleBtn', batchToggle],
    ['batchActionsMenu', batchMenu],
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
    assert.equal(batchToggle.classList.contains('hidden-viewer'), true);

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
    assert.equal(batchToggle.classList.contains('hidden-viewer'), false);
  } finally {
    Object.assign(state, savedState);
  }
});
