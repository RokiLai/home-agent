import test from 'node:test';
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';

// Global mocks for Node environment
globalThis.localStorage = {
  getItem() { return null; },
  setItem() {},
  removeItem() {}
};
globalThis.window = {
  location: { origin: 'http://homeagent.test', hash: '#/dashboard' },
  addEventListener() {},
  removeEventListener() {}
};

// Helper to mock DOM elements
function createElement(initial = {}) {
  const classes = new Set((initial.className || '').split(/\s+/).filter(Boolean));
  const attrs = new Map();
  const children = [];

  const el = {
    id: initial.id || '',
    tagName: (initial.tagName || 'div').toUpperCase(),
    dataset: initial.dataset || {},
    innerText: initial.innerText || '',
    innerHTML: initial.innerHTML || '',
    value: initial.value || '',
    title: initial.title || '',
    children,
    parentElement: null,
    className: initial.className || '',
    classList: {
      add(...names) {
        names.forEach(n => classes.add(n));
        el.className = [...classes].join(' ');
      },
      remove(...names) {
        names.forEach(n => classes.delete(n));
        el.className = [...classes].join(' ');
      },
      contains(n) {
        return classes.has(n);
      },
      toggle(n, force) {
        if (force === undefined) {
          if (classes.has(n)) classes.delete(n);
          else classes.add(n);
        } else if (force) {
          classes.add(n);
        } else {
          classes.delete(n);
        }
        el.className = [...classes].join(' ');
      }
    },
    setAttribute(k, v) { attrs.set(k, String(v)); },
    getAttribute(k) { return attrs.get(k) ?? null; },
    removeAttribute(k) { attrs.delete(k); },
    hasAttribute(k) { return attrs.has(k); },
    appendChild(c) {
      c.parentElement = el;
      children.push(c);
      return c;
    },
    removeChild(c) {
      const idx = children.indexOf(c);
      if (idx !== -1) {
        children.splice(idx, 1);
        c.parentElement = null;
      }
      return c;
    },
    querySelector(sel) {
      if (sel.startsWith('.')) {
        const c = sel.slice(1);
        return children.find(ch => ch.classList.contains(c)) || null;
      }
      return null;
    },
    querySelectorAll(sel) {
      if (sel.startsWith('.')) {
        const c = sel.slice(1);
        return children.filter(ch => ch.classList.contains(c));
      }
      return [];
    },
    focus() { el._focused = true; },
    blur() { el._focused = false; },
    addEventListener() {},
    removeEventListener() {},
    ...initial
  };
  return el;
}

// ---------------------------------------------------------------------------
// 1. Command and Sync Status Mapping Tests (Negative & Comprehensive Enum Tests)
// ---------------------------------------------------------------------------

test('command status mapping maps all model enums correctly and protects against unknown/undefined', async () => {
  const { mapCommandStatus, isTerminalCommandStatus } = await import('../static/js/commands.js');

  // Authoritative statuses from internal/command/model.go
  assert.equal(mapCommandStatus('queued'), '排队中');
  assert.equal(mapCommandStatus('dispatching'), '正在下发');
  assert.equal(mapCommandStatus('dispatched'), '已下发');
  assert.equal(mapCommandStatus('accepted'), '设备已接受');
  assert.equal(mapCommandStatus('succeeded'), '成功');
  assert.equal(mapCommandStatus('failed'), '失败');
  assert.equal(mapCommandStatus('timed_out'), '超时');
  assert.equal(mapCommandStatus('canceled'), '已取消');
  assert.equal(mapCommandStatus('interrupted'), '已中断');
  assert.equal(mapCommandStatus('legacy_untracked'), '旧客户端未关联');

  // Negative assertions: unknown, empty or malformed strings must NEVER report success
  assert.equal(mapCommandStatus('unknown_status'), '未知状态 (unknown_status)');
  assert.equal(mapCommandStatus(''), '未知状态');
  assert.equal(mapCommandStatus(null), '未知状态');
  assert.equal(mapCommandStatus(undefined), '未知状态');

  // Terminal status assertions per internal/command/model.go
  assert.equal(isTerminalCommandStatus('succeeded'), true);
  assert.equal(isTerminalCommandStatus('failed'), true);
  assert.equal(isTerminalCommandStatus('timed_out'), true);
  assert.equal(isTerminalCommandStatus('canceled'), true);
  assert.equal(isTerminalCommandStatus('interrupted'), true);
  assert.equal(isTerminalCommandStatus('legacy_untracked'), true); // terminal, but not success

  // Negative assertions for non-terminal statuses
  assert.equal(isTerminalCommandStatus('queued'), false);
  assert.equal(isTerminalCommandStatus('dispatching'), false);
  assert.equal(isTerminalCommandStatus('dispatched'), false);
  assert.equal(isTerminalCommandStatus('accepted'), false);
  assert.equal(isTerminalCommandStatus('arbitrary_unknown'), false);
});

// ---------------------------------------------------------------------------
// 2. Navigation & Routing Architecture Tests
// ---------------------------------------------------------------------------

test('router parses 4 primary navigations, backward-compatible redirects, and device detail route', async () => {
  const { parseRoute, switchPage, pageMeta, normalizeDetailSection, normalizeSettingsSection } = await import('../static/js/router.js');

  // 1. Primary pages exist in pageMeta (dashboard is retired -> devices is default landing)
  assert.equal(pageMeta.dashboard, undefined, 'dashboard must be retired from pageMeta');
  assert.ok(pageMeta.devices, 'devices must exist in pageMeta');
  assert.ok(pageMeta.files, 'files must exist in pageMeta');
  assert.ok(pageMeta.commands, 'commands must exist in pageMeta');
  assert.ok(pageMeta.settings, 'settings must exist in pageMeta');

  // 2. Route parsing & legacy landing redirects
  assert.deepEqual(parseRoute(''), { page: 'devices', deviceId: null, section: null });
  assert.deepEqual(parseRoute('dashboard'), { page: 'devices', deviceId: null, section: null });
  assert.deepEqual(parseRoute('devices'), { page: 'devices', deviceId: null, section: null });
  assert.deepEqual(parseRoute('files'), { page: 'files', deviceId: null, section: null });
  assert.deepEqual(parseRoute('commands'), { page: 'commands', deviceId: null, section: null });
  assert.deepEqual(parseRoute('settings'), { page: 'settings', deviceId: null, section: 'general' });
  assert.deepEqual(parseRoute('settings/all'), { page: 'settings', deviceId: null, section: 'all' });

  // 3. Backward compatible routes
  assert.deepEqual(parseRoute('onboarding'), { page: 'onboarding', deviceId: null, section: null });
  assert.deepEqual(parseRoute('github'), { page: 'settings', deviceId: null, section: 'access' });
  assert.deepEqual(parseRoute('users'), { page: 'settings', deviceId: null, section: 'access' });

  // 4. Device detail routes: #/devices/<deviceId>/<section>
  assert.deepEqual(parseRoute('devices/mac-book-1/overview'), {
    page: 'deviceDetail',
    deviceId: 'mac-book-1',
    section: 'overview'
  });
  assert.deepEqual(parseRoute('devices/win-pc-2/health'), {
    page: 'deviceDetail',
    deviceId: 'win-pc-2',
    section: 'overview'
  });
  assert.deepEqual(parseRoute('devices/win-pc-2/settings'), {
    page: 'deviceDetail',
    deviceId: 'win-pc-2',
    section: 'network'
  });

  // Default section when omitted
  assert.deepEqual(parseRoute('devices/server-linux-3'), {
    page: 'deviceDetail',
    deviceId: 'server-linux-3',
    section: 'overview'
  });

  // Normalization helpers
  assert.equal(normalizeDetailSection('ssh'), 'overview');
  assert.equal(normalizeDetailSection('commands'), 'commands');
  assert.equal(normalizeSettingsSection('version'), 'general');
  assert.equal(normalizeSettingsSection('users'), 'access');

  // Negative test: invalid hash falls back to devices
  assert.deepEqual(parseRoute('non-existent-xyz-foo'), {
    page: 'devices',
    deviceId: null,
    section: null
  });
});

test('switchPage activates corresponding views, syncs aria-current, and highlights devices for onboarding/detail', async () => {
  const domNodes = new Map();
  const pageViews = ['Devices', 'Files', 'Commands', 'Settings', 'Onboarding', 'DeviceDetail'];

  pageViews.forEach(name => {
    domNodes.set(`page${name}`, createElement({ id: `page${name}`, className: 'page-view' }));
  });

  const navDevices = createElement({ id: 'navDevices', className: 'nav-item', dataset: { page: 'devices' } });
  const navFiles = createElement({ id: 'navFiles', className: 'nav-item', dataset: { page: 'files' } });
  const navCommands = createElement({ id: 'navCommands', className: 'nav-item', dataset: { page: 'commands' } });
  const navSettings = createElement({ id: 'navSettings', className: 'nav-item', dataset: { page: 'settings' } });
  const mobileNavDevices = createElement({ id: 'mobileNavDevices', className: 'nav-item mobile-nav-item', dataset: { page: 'devices' } });

  const titleEl = createElement({ id: 'currentPageTitle' });
  const descEl = createElement({ id: 'currentPageDesc' });
  const adminMain = createElement({ id: 'adminMain', dataset: {} });
  domNodes.set('currentPageTitle', titleEl);
  domNodes.set('currentPageDesc', descEl);
  domNodes.set('adminMain', adminMain);

  globalThis.document = {
    getElementById(id) { return domNodes.get(id) || null; },
    querySelectorAll(selector) {
      if (selector === '.nav-item') return [navDevices, navFiles, navCommands, navSettings, mobileNavDevices];
      if (selector === '.page-view') return pageViews.map(n => domNodes.get(`page${n}`));
      return [];
    }
  };

  const { switchPage } = await import('../static/js/router.js');
  const { state } = await import('../static/js/state.js');

  switchPage('dashboard');
  assert.equal(state.currentPage, 'devices');
  assert.equal(navDevices.classList.contains('active'), true);
  assert.equal(navDevices.getAttribute('aria-current'), 'page');
  assert.equal(mobileNavDevices.getAttribute('aria-current'), 'page');
  assert.equal(domNodes.get('pageDevices').classList.contains('active'), true);

  switchPage('deviceDetail', { deviceId: 'dev-123', section: 'overview' });
  assert.equal(state.currentPage, 'deviceDetail');
  assert.equal(navDevices.classList.contains('active'), true, 'Parent nav for deviceDetail must be navDevices');
  assert.equal(domNodes.get('pageDeviceDetail').classList.contains('active'), true);

  switchPage('onboarding');
  assert.equal(state.currentPage, 'onboarding');
  assert.equal(navDevices.classList.contains('active'), true, 'Parent nav for onboarding must be navDevices');
  assert.equal(domNodes.get('pageOnboarding').classList.contains('active'), true);
});

// ---------------------------------------------------------------------------
// 3. Dashboard Reduction & Focus Assertions
// ---------------------------------------------------------------------------

test('updateStats, empty-fleet onboarding CTA on renderDevices, and theme toggle persistence', async () => {
  const { updateStats, renderDevices } = await import('../static/js/devices/render.js');
  const { getStoredTheme, applyTheme, toggleTheme, THEME_STORAGE_KEY } = await import('../static/js/theme.js');
  const { state } = await import('../static/js/state.js');

  const deviceContainer = createElement({ id: 'deviceContainer' });
  const navDeviceBadge = createElement({ id: 'navDeviceBadge' });
  const deviceListCount = createElement({ id: 'deviceListCount' });
  const filterAll = createElement({ id: 'filterCountAll' });
  const filterHealthy = createElement({ id: 'filterCountHealthy' });
  const filterDegraded = createElement({ id: 'filterCountDegraded' });
  const filterOffline = createElement({ id: 'filterCountOffline' });
  const themeBtn = createElement({ id: 'themeToggleBtn' });
  const docRoot = createElement({ tagName: 'HTML', dataset: {} });

  const map = new Map([
    ['deviceContainer', deviceContainer],
    ['navDeviceBadge', navDeviceBadge],
    ['deviceListCount', deviceListCount],
    ['filterCountAll', filterAll],
    ['filterCountHealthy', filterHealthy],
    ['filterCountDegraded', filterDegraded],
    ['filterCountOffline', filterOffline],
    ['themeToggleBtn', themeBtn]
  ]);

  globalThis.document = {
    documentElement: docRoot,
    getElementById: id => map.get(id) || null,
    querySelectorAll: () => []
  };

  state.devices = [];
  state.currentFilter = 'all';
  state.currentUser = { role: 'owner' };
  updateStats();
  renderDevices();
  assert.match(deviceContainer.innerHTML, /接入第一台设备/);
  assert.match(deviceContainer.innerHTML, /href="#\/onboarding"/);

  state.devices = [
    { id: 'd-ok-1', hostname: 'host-ok-1', health: { status: 'healthy', reasons: [] } },
    { id: 'd-deg-1', hostname: 'host-deg-1', health: { status: 'degraded', reasons: [{ summary: '高内存占用' }] } },
    { id: 'd-off-1', hostname: 'host-off-1', health: { status: 'offline', reasons: [{ summary: '心跳超时' }] } }
  ];
  updateStats();
  assert.equal(navDeviceBadge.innerText, 3);
  assert.equal(deviceListCount.innerText, '3 台设备');
  assert.equal(filterAll.textContent, '3');
  assert.equal(filterHealthy.textContent, '1');
  assert.equal(filterDegraded.textContent, '1');
  assert.equal(filterOffline.textContent, '1');

  const store = new Map();
  globalThis.localStorage = {
    getItem: k => store.get(k) ?? null,
    setItem: (k, v) => store.set(k, v),
    removeItem: k => store.delete(k)
  };
  assert.equal(getStoredTheme(), 'light');
  applyTheme('light');
  assert.equal(docRoot.dataset.theme, 'light');
  assert.equal(themeBtn.getAttribute('aria-pressed'), 'false');
  assert.equal(toggleTheme(), 'dark');
  assert.equal(store.get(THEME_STORAGE_KEY), 'dark');
  assert.equal(docRoot.dataset.theme, 'dark');
  assert.equal(themeBtn.getAttribute('aria-pressed'), 'true');
});

// ---------------------------------------------------------------------------
// 4. Device Detail Page Rendering & Tab Switching
// ---------------------------------------------------------------------------

test('renderDeviceDetail renders overview and health sections with missing metrics safeguard', async () => {
  const { renderDeviceDetailView } = await import('../static/js/devices/render.js');
  const { state } = await import('../static/js/state.js');

  const container = createElement({ id: 'deviceDetailContainer' });
  const title = createElement({ id: 'deviceDetailTitle' });
  const badge = createElement({ id: 'deviceDetailBadge' });

  globalThis.document = {
    getElementById(id) {
      if (id === 'deviceDetailContainer') return container;
      if (id === 'deviceDetailTitle') return title;
      if (id === 'deviceDetailBadge') return badge;
      return null;
    },
    querySelectorAll() { return []; }
  };

  const dev = {
    id: 'mac-prod-01',
    hostname: 'MacBook-Pro.local',
    alias: '开发笔记本',
    os: 'darwin',
    arch: 'arm64',
    mac: '02:42:ac:11:00:02',
    ssh_user: 'developer',
    ssh_port: 22,
    addresses: ['192.168.1.50'],
    connected: true,
    sync_status: 'synced',
    health: {
      status: 'degraded',
      reasons: [{ code: 'high_mem', severity: 'warning', summary: '内存使用率 89%' }],
      metrics: {
        cpu_usage: 12.5,
        sampled_at: '2026-09-09T10:00:00Z'
        // mem_usage is missing!
      }
    }
  };

  state.devices = [dev];

  // Render overview section
  renderDeviceDetailView('mac-prod-01', 'overview');
  assert.match(title.innerText, /开发笔记本/);
  assert.match(container.innerHTML, /MacBook-Pro\.local/);
  assert.match(container.innerHTML, /192\.168\.1\.50/);
  assert.match(container.innerHTML, /内存使用率 89%/);

  // Render health section
  renderDeviceDetailView('mac-prod-01', 'health');
  assert.match(container.innerHTML, /内存使用率 89%/);
  assert.match(container.innerHTML, /CPU/);
  // Negative assertion: missing memory metric must show fallback, not '0' or crash
  assert.match(container.innerHTML, /未上报/);

  // Negative assertion: non-existent device ID displays error state and provides back link
  renderDeviceDetailView('unknown-device-id-999', 'overview');
  assert.match(container.innerHTML, /未找到该设备或暂无访问权限/);
  assert.match(container.innerHTML, /href="#\/devices"/);
});
