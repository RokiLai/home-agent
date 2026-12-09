import test from 'node:test';
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { readIndexHTML, readStyleCSS } from './helpers/assets.mjs';
import { makeEl } from './helpers/dom-mock.mjs';

globalThis.window = { location: { origin: 'http://homeagent.test', hash: '#/devices' }, addEventListener() {} };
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
    dispatch(type, evt = {}) {
      for (const fn of [...(listeners.get(type) || [])]) {
        fn({ target: this, preventDefault() {}, stopPropagation() {}, ...evt });
      }
    }
  };
}

test('unifies Chinese status and role labels while preserving English codes in titles', async () => {
  const html = await readIndexHTML();
  assert.doesNotMatch(html, /单行快速接入向导 \(Zero-Touch\)/);
  assert.match(html, /title="Zero-Touch 自动注册">单行快速接入向导/);
  assert.match(html, /id="adminRoleBadge"[^>]*title="Owner"[^>]*>所有者</);

  const { createDeviceCardHTML, renderDeviceDetailView, renderDashboardFocus } = await import('../static/js/devices/render.js');
  const { openHealthModal, closeHealthModal } = await import('../static/js/devices/actions-health.js');
  const { updateRBACVisibility } = await import('../static/js/auth.js');
  const { state } = await import('../static/js/state.js');
  const savedState = { ...state };

  const dev = {
    id: 'dev-zh-1',
    hostname: 'zh-node',
    os: 'linux',
    arch: 'amd64',
    addresses: ['10.0.0.8', '240e::8'],
    ddns_domain: 'zh.rokilai.online',
    connected: false,
    sync_status: 'synced',
    health: { status: 'degraded', reasons: [{ code: 'memory_pressure', severity: 'warning', summary: '内存偏高' }] }
  };

  const cardHTML = createDeviceCardHTML(dev);
  assert.match(cardHTML, />\s*异常 \(1\)\s*</);
  assert.match(cardHTML, /title="[^"]*DEGRADED/);
  assert.match(cardHTML, />\s*已同步\s*</);
  assert.match(cardHTML, /title="SSH 密钥已同步 \(SYNCED\)"/);
  assert.match(cardHTML, /tabindex="0"/);

  const container = makeNode({ id: 'deviceDetailContainer' });
  const badgeEl = makeNode({ id: 'deviceDetailBadge' });
  const titleEl = makeNode({ id: 'deviceDetailTitle' });
  const actionable = makeNode({ id: 'dashboardActionableList' });
  const healthBadgeModal = makeNode({ id: 'healthModalStatusBadge' });
  const roleBadge = makeNode({ id: 'adminRoleBadge' });
  const healthModal = makeNode({ id: 'deviceHealthModal', className: 'modal-backdrop hidden' });

  const elMap = new Map([
    ['deviceDetailContainer', container], ['deviceDetailBadge', badgeEl], ['deviceDetailTitle', titleEl],
    ['dashboardActionableList', actionable], ['deviceHealthModal', healthModal],
    ['healthModalTitle', makeNode()], ['healthModalSubtitle', makeNode()],
    ['healthModalStatusBadge', healthBadgeModal], ['healthModalReasonsList', makeNode()],
    ['healthModalFactsGrid', makeNode()], ['healthModalEventsTimeline', makeNode()],
    ['adminRoleBadge', roleBadge], ['userMenuToggleBtn', makeNode()], ['userAvatarInitial', makeNode()],
    ['adminUsernameDisplay', makeNode()], ['userMenuUsername', makeNode()]
  ]);
  globalThis.document = {
    body: makeNode(), activeElement: null,
    getElementById: id => elMap.get(id) || null,
    querySelectorAll: () => [],
    querySelector: () => null
  };
  globalThis.fetch = async () => new Response(JSON.stringify({ events: [] }), { status: 200 });

  try {
    state.devices = [dev];
    renderDeviceDetailView(dev.id, 'ssh');
    assert.match(badgeEl.innerHTML, /<span class="health-badge health-degraded" title="DEGRADED">异常<\/span>/);
    assert.match(container.innerHTML, /<span class="status-badge status-synced" title="SSH 密钥已同步 \(SYNCED\)">已同步<\/span>/);

    renderDashboardFocus();
    assert.match(actionable.innerHTML, />[\s\r\n]*异常[\s\r\n]*<\/span>/);
    assert.match(actionable.innerHTML, /title="DEGRADED"/);

    await openHealthModal(dev.id);
    assert.equal(healthBadgeModal.innerText, '异常');
    assert.equal(healthBadgeModal.title, 'DEGRADED');
    closeHealthModal();

    state.currentUser = { username: 'alice', role: 'admin' };
    updateRBACVisibility();
    assert.equal(roleBadge.innerText, '管理员');
    assert.equal(roleBadge.title, 'Admin');
  } finally {
    Object.assign(state, savedState);
  }
});

test('supports keyboard navigation on copy chips, ARIA tablists, and dropdown Escape focus restore', async () => {
  const html = await readIndexHTML();
  assert.match(html, /class="detail-tab-nav" role="tablist"/);
  assert.match(html, /class="detail-tab-nav settings-tab-nav" role="tablist"/);
  assert.match(html, /class="tab-group onboarding-os-tabs" role="tablist"/);
  assert.match(html, /id="deviceDetailContainer" role="tabpanel"/);

  const copied = [];
  const savedSetTimeout = globalThis.setTimeout;
  const savedNav = globalThis.navigator;
  globalThis.setTimeout = () => 1;
  Object.defineProperty(globalThis, 'navigator', {
    configurable: true,
    value: { clipboard: { writeText: async text => { copied.push(text); } } }
  });

  const chip = makeNode({ className: 'ip-chip btn-copy-ip', dataset: { ip: '10.1.2.3', copyMsg: '已复制 IPv4' } });
  const tab1 = makeNode({ id: 'tab-1', role: 'tab', clicked: 0, focused: 0, focus() { this.focused++; }, click() { this.clicked++; } });
  tab1.setAttribute('role', 'tab');
  const tabHidden = makeNode({ id: 'tab-h', className: 'hidden', role: 'tab', clicked: 0, focused: 0, focus() { this.focused++; }, click() { this.clicked++; } });
  tabHidden.setAttribute('role', 'tab');
  const tab2 = makeNode({ id: 'tab-2', role: 'tab', clicked: 0, focused: 0, focus() { this.focused++; }, click() { this.clicked++; } });
  tab2.setAttribute('role', 'tab');

  const tablist = makeNode({
    querySelectorAll: sel => (sel === '[role="tab"]' ? [tab1, tabHidden, tab2] : [])
  });
  tablist.setAttribute('role', 'tablist');

  const menu = makeNode({ className: 'header-dropdown-menu is-open' });
  const trigger = makeNode({ id: 'userMenuToggleBtn', focused: 0, focus() { this.focused++; } });
  trigger.setAttribute('aria-expanded', 'true');

  const toast = makeNode({ id: 'toast' });
  const toastMsg = makeNode({ id: 'toastMsg' });
  globalThis.document = {
    body: makeNode(),
    getElementById: id => ({ toast, toastMsg }[id] || null),
    querySelector: sel => (sel.includes('aria-expanded="true"') ? trigger : null),
    querySelectorAll: sel => {
      if (sel === '.btn-copy-ip') return [chip];
      if (sel === '[role="tablist"]') return [tablist];
      if (sel.includes('.header-dropdown-menu.is-open')) return [menu];
      if (sel.includes('aria-expanded="true"')) return [trigger];
      return [];
    }
  };

  try {
    const { bindCopyChipKeyboard, bindTablistKeyboardNav, syncTablistSelection } = await import('../static/js/a11y.js');
    const { closeAllDropdowns } = await import('../static/js/modals.js');

    bindCopyChipKeyboard(globalThis.document);
    assert.equal(chip.getAttribute('tabindex'), '0');
    assert.equal(chip.getAttribute('role'), 'button');
    chip.dispatch('keydown', { key: 'Enter' });
    chip.dispatch('keydown', { key: ' ' });
    await new Promise(r => savedSetTimeout(r, 10));
    assert.deepEqual(copied, ['10.1.2.3', '10.1.2.3']);

    bindTablistKeyboardNav(globalThis.document);
    tablist.dispatch('keydown', { key: 'ArrowRight', target: tab1 });
    assert.equal(tab2.focused, 1);
    assert.equal(tab2.clicked, 1);
    tablist.dispatch('keydown', { key: 'Home', target: tab2 });
    assert.equal(tab1.focused, 1);

    syncTablistSelection([tab1, tab2], el => el === tab2);
    assert.equal(tab1.getAttribute('aria-selected'), 'false');
    assert.equal(tab1.getAttribute('tabindex'), '-1');
    assert.equal(tab2.getAttribute('aria-selected'), 'true');
    assert.equal(tab2.getAttribute('tabindex'), '0');

    closeAllDropdowns({ restoreFocus: true });
    assert.equal(menu.classList.contains('is-open'), false);
    assert.equal(trigger.getAttribute('aria-expanded'), 'false');
    assert.equal(trigger.focused, 1);
  } finally {
    globalThis.setTimeout = savedSetTimeout;
    if (savedNav !== undefined) Object.defineProperty(globalThis, 'navigator', { configurable: true, value: savedNav });
  }
});

test('sorts devices and toggles desktop table view vs compact card view', async () => {
  const { state } = await import('../static/js/state.js');
  const { renderDevices, sortDevicesList } = await import('../static/js/devices/render.js');
  const savedState = { ...state };
  const savedMatchMedia = globalThis.window.matchMedia;

  const sample = [
    { id: 'd-ok', hostname: 'beta', os: 'linux', arch: 'amd64', addresses: ['10.0.0.1'], sync_updated_at: '2026-01-03T10:00:00Z', health: { status: 'healthy', reasons: [] } },
    { id: 'd-off', hostname: 'zeta', os: 'darwin', arch: 'arm64', addresses: ['10.0.0.2'], sync_updated_at: '2026-01-01T10:00:00Z', health: { status: 'offline', reasons: [] } },
    { id: 'd-deg', hostname: 'alpha', os: 'windows', arch: 'amd64', addresses: ['10.0.0.3'], sync_updated_at: '2026-01-02T10:00:00Z', health: { status: 'degraded', reasons: [{ summary: '告警' }] } }
  ];

  assert.deepEqual(sortDevicesList(sample, 'default').map(item => item.id), ['d-ok', 'd-off', 'd-deg']);
  assert.deepEqual(sortDevicesList(sample, 'status').map(item => item.id), ['d-off', 'd-deg', 'd-ok']);
  assert.deepEqual(sortDevicesList(sample, 'name').map(item => item.id), ['d-deg', 'd-ok', 'd-off']);
  assert.deepEqual(sortDevicesList(sample, 'last_sync').map(item => item.id), ['d-ok', 'd-deg', 'd-off']);

  const deviceContainer = makeNode({ id: 'deviceContainer', firstChild: null });
  globalThis.document = {
    body: makeNode(),
    getElementById: id => (id === 'deviceContainer' ? deviceContainer : null),
    querySelectorAll: () => []
  };

  try {
    state.devices = sample;
    state.currentFilter = 'all';
    state.deviceSortBy = 'status';
    state.deviceViewMode = 'table';

    globalThis.window.matchMedia = () => ({ matches: false });
    renderDevices();
    assert.equal(deviceContainer.classList.contains('device-grid-table'), true);
    assert.match(deviceContainer.innerHTML, /<table class="data-table device-table">/);
    assert.ok(deviceContainer.innerHTML.indexOf('zeta') < deviceContainer.innerHTML.indexOf('beta'));

    globalThis.window.matchMedia = () => ({ matches: true });
    renderDevices();
    assert.equal(deviceContainer.classList.contains('device-grid-table'), false);
    assert.match(deviceContainer.innerHTML, /class="device-card"/);
  } finally {
    globalThis.window.matchMedia = savedMatchMedia;
    Object.assign(state, savedState);
  }
});

test('removes inline style attributes from core card, dashboard, health modal JS and settings tabs', async () => {
  const [html, css, cardSrc, renderSrc, healthSrc] = await Promise.all([
    readIndexHTML(),
    readStyleCSS(),
    readFile(new URL('../static/js/devices/render-card.js', import.meta.url), 'utf8'),
    readFile(new URL('../static/js/devices/render.js', import.meta.url), 'utf8'),
    readFile(new URL('../static/js/devices/actions-health.js', import.meta.url), 'utf8')
  ]);

  assert.doesNotMatch(cardSrc, /\bstyle="/);
  assert.doesNotMatch(renderSrc, /\bstyle="/);
  assert.doesNotMatch(healthSrc, /\bstyle="/);
  assert.doesNotMatch(html, /class="detail-tab-nav settings-tab-nav"[^>]*\bstyle=/);
  assert.match(css, /\.device-table-wrap\s*\{/);
  assert.match(css, /\.health-reason-card\s*\{/);
  assert.match(css, /--sky:\s*#38bdf8;/);
});
