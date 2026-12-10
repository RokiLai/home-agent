import test from 'node:test';
import assert from 'node:assert/strict';
import { readIndexHTML, readStyleCSS } from './helpers/assets.mjs';

async function loadCSS() {
  return await readStyleCSS();
}

async function loadHTML() {
  return await readIndexHTML();
}

globalThis.window = globalThis.window || { location: { origin: 'http://127.0.0.1:8888' } };
globalThis.localStorage = { getItem() { return null; }, setItem() {}, removeItem() {} };

test('closeActiveModal cleans up modal state and restores focus to trigger element', async () => {
  let triggerFocused = false;
  const triggerEl = {
    focus() { triggerFocused = true; }
  };

  const renameModal = { classList: { add() {}, remove() {} } };
  const renameDeviceInfo = { innerText: '' };
  const renameDeviceMac = { innerText: '' };
  const deviceAliasInput = { value: '', focus() {} };

  globalThis.document = {
    body: {
      classList: { add() {}, remove() {} },
      contains(el) { return el === triggerEl; }
    },
    getElementById(id) {
      if (id === 'renameModal') return renameModal;
      if (id === 'renameDeviceInfo') return renameDeviceInfo;
      if (id === 'renameDeviceMac') return renameDeviceMac;
      if (id === 'deviceAliasInput') return deviceAliasInput;
      return null;
    }
  };

  const { state } = await import('../static/js/state.js');
  const { openRenameModal, closeActiveModal, isAnyModalOpen } = await import('../static/js/modals.js');

  openRenameModal('dev-42', 'my-laptop', 'Laptop', 'aa:bb:cc:dd:ee:ff', triggerEl);
  assert.equal(state.currentRenameDeviceId, 'dev-42');
  assert.equal(isAnyModalOpen(), true);

  // Close via closeActiveModal (simulating Escape key or backdrop)
  closeActiveModal();

  assert.equal(state.currentRenameDeviceId, '', 'currentRenameDeviceId must be reset');
  assert.equal(isAnyModalOpen(), false, 'modal state must be closed');
  assert.equal(triggerFocused, true, 'focus must be restored to trigger element');
});

// ---------------------------------------------------------------------------
// 12. Programmatic Focus Fallback to #currentPageTitle Test
// ---------------------------------------------------------------------------

test('requestCloseModal falls back to #currentPageTitle when trigger element is detached', async () => {
  let pageTitleFocused = false;
  const pageTitleEl = {
    focus() { pageTitleFocused = true; }
  };
  const detachedTrigger = {
    focus() { throw new Error('detached element should not be focused'); }
  };

  globalThis.document = {
    body: {
      classList: { add() {}, remove() {} },
      contains(el) { return el !== detachedTrigger; } // trigger is detached
    },
    getElementById(id) {
      if (id === 'currentPageTitle') return pageTitleEl;
      if (id === 'ipModal') return { classList: { add() {}, remove() {} } };
      if (id === 'ipModalTitle') return { innerText: '' };
      if (id === 'ipModalDesc') return { innerText: '' };
      if (id === 'ipModalList') return { innerHTML: '', appendChild() {} };
      return null;
    },
    createElement() {
      return {
        className: '',
        innerHTML: '',
        appendChild() {},
        querySelector() { return { addEventListener() {} }; }
      };
    }
  };

  const { openIpModal, closeIpModal } = await import('../static/js/modals.js');

  openIpModal('host-1', 'IPv4', ['1.2.3.4'], detachedTrigger);
  closeIpModal();

  assert.equal(pageTitleFocused, true, 'focus must fall back to #currentPageTitle when trigger is detached');
});

// ---------------------------------------------------------------------------
// 13. Theme Toggle Initialization & Keyboard-Accessible State Test
// ---------------------------------------------------------------------------

test('initTheme initializes stored light/dark theme and toggles button state idempotently', async () => {
  const attrs = new Map();
  let clickHandler = null;
  const themeBtn = {
    dataset: {},
    title: '',
    addEventListener(ev, fn) { if (ev === 'click') clickHandler = fn; },
    setAttribute(k, v) { attrs.set(k, String(v)); }
  };
  const docRoot = {
    dataset: {},
    setAttribute(k, v) { if (k === 'data-theme') this.dataset.theme = v; }
  };
  const store = new Map();
  globalThis.localStorage = {
    getItem: k => store.get(k) ?? null,
    setItem: (k, v) => store.set(k, v)
  };
  globalThis.document = {
    documentElement: docRoot,
    getElementById: id => (id === 'themeToggleBtn' ? themeBtn : null)
  };

  const { initTheme } = await import('../static/js/theme.js');
  assert.equal(initTheme(), 'light');
  assert.equal(attrs.get('aria-pressed'), 'false');
  assert.equal(typeof clickHandler, 'function');

  clickHandler();
  assert.equal(docRoot.dataset.theme, 'dark');
  assert.equal(store.get('homeagent_theme'), 'dark');
  assert.equal(attrs.get('aria-pressed'), 'true');

  clickHandler();
  assert.equal(docRoot.dataset.theme, 'light');
  assert.equal(store.get('homeagent_theme'), 'light');
  assert.equal(attrs.get('aria-pressed'), 'false');
});

// ---------------------------------------------------------------------------
// 14. GitHub Device Flow In-Flight Race Condition Test
// ---------------------------------------------------------------------------

test('startGitHubDeviceFlow aborts flow when another modal opens while request is in flight', async () => {
  const toastMsg = { innerText: '' };
  const toast = { classList: { add() {}, remove() {} } };
  const btnGithubLogin = { disabled: false };
  const githubUserCodeDisplay = { innerText: '' };
  const githubVerifyLink = { href: '' };
  const renameModal = { classList: { add() {}, remove() {} } };
  const githubDeviceModal = { classList: { add() {}, remove() {} } };

  globalThis.document = {
    body: {
      classList: { add() {}, remove() {} },
      contains() { return true; }
    },
    getElementById(id) {
      if (id === 'toastMsg') return toastMsg;
      if (id === 'toast') return toast;
      if (id === 'btnGithubLogin') return btnGithubLogin;
      if (id === 'githubUserCodeDisplay') return githubUserCodeDisplay;
      if (id === 'githubVerifyLink') return githubVerifyLink;
      if (id === 'renameModal') return renameModal;
      if (id === 'renameDeviceInfo') return { innerText: '' };
      if (id === 'renameDeviceMac') return { innerText: '' };
      if (id === 'deviceAliasInput') return { value: '', focus() {} };
      if (id === 'githubDeviceModal') return githubDeviceModal;
      return null;
    }
  };

  let resolveDeviceCode;
  let pollCalled = false;

  globalThis.fetch = async (url) => {
    if (url.includes('/device-code')) {
      return new Promise((resolve) => {
        resolveDeviceCode = () => resolve({
          ok: true,
          json: async () => ({ user_code: 'ABCD-1234', verification_uri: 'https://github.com/login/device' })
        });
      });
    }
    if (url.includes('/poll')) {
      pollCalled = true;
      return { ok: true, json: async () => ({ status: 'pending' }) };
    }
    return { ok: true, json: async () => ({}) };
  };

  const { openRenameModal, closeRenameModal, isAnyModalOpen, getActiveModalId } = await import('../static/js/modals.js');
  const { startGitHubDeviceFlow } = await import('../static/js/github.js');

  // Step 1: Start GitHub device flow (no modal open initially)
  assert.equal(isAnyModalOpen(), false);
  const flowPromise = startGitHubDeviceFlow();

  // Step 2: While device-code fetch is in flight, user opens renameModal
  openRenameModal('dev-race-1', 'host-race-1', 'alias-race-1', 'mac-race-1');
  assert.equal(getActiveModalId(), 'renameModal');

  // Step 3: Now the device-code request resolves
  resolveDeviceCode();
  await flowPromise;

  // Step 4: Assertions
  // Active modal must still be renameModal, not githubDeviceModal
  assert.equal(getActiveModalId(), 'renameModal', 'activeModalId must remain renameModal');
  assert.equal(pollCalled, false, 'pollGitHubAuth must NOT be started when in-flight modal collision occurs');

  // Clean up
  closeRenameModal();
  assert.equal(isAnyModalOpen(), false);
});

// ---------------------------------------------------------------------------
// 15. Device Card Mobile Actions & Health Modal Interaction Test
// ---------------------------------------------------------------------------

test('device card actions, health modal, and dropdowns interact properly in mobile DOM', async () => {
  const elements = new Map();

  function makeEl(id) {
    const classes = new Set(['hidden']);
    const el = {
      id,
      innerText: '',
      innerHTML: '',
      value: '',
      style: {},
      focus() {},
      classList: {
        add(...names) { names.forEach(n => classes.add(n)); },
        remove(...names) { names.forEach(n => classes.delete(n)); },
        contains(n) { return classes.has(n); }
      },
      appendChild() {},
      querySelector() {
        return {
          addEventListener() {},
          focus() {}
        };
      }
    };
    elements.set(id, el);
    return el;
  }

  ['deviceHealthModal', 'healthModalTitle', 'healthModalSubtitle', 'healthModalStatusBadge',
   'healthModalReasonsList', 'healthModalFactsGrid', 'healthModalEventsTimeline',
   'toast', 'toastMsg'].forEach(id => makeEl(id));

  globalThis.window = { location: { origin: 'http://homeagent.test' } };
  globalThis.localStorage = { getItem() { return null; } };
  globalThis.document = {
    body: {
      classList: {
        add() {},
        remove() {},
        contains() { return false; }
      }
    },
    getElementById(id) {
      return elements.get(id) || null;
    },
    createElement() {
      return makeEl('temp');
    },
    querySelectorAll() {
      return [];
    }
  };

  const { state } = await import('../static/js/state.js');
  const { openHealthModal, closeHealthModal } = await import('../static/js/devices/actions.js');
  const { isAnyModalOpen, getActiveModalId } = await import('../static/js/modals.js');

  state.devices = [{
    id: 'mobile-dev-001',
    hostname: 'test-mobile-host',
    alias: '移动测试设备',
    mac: '11:22:33:44:55:66',
    agent_version: 'v0.7.0',
    os: 'linux',
    arch: 'arm64',
    health: {
      status: 'degraded',
      facts: {
        observed_at: '2026-08-26T12:00:00Z',
        uptime_seconds: 7200,
        logical_cpu_count: 8
      },
      reasons: [{
        code: 'memory_high',
        severity: 'warning',
        summary: '内存使用率过高 (88%)',
        suggested_action: '检查后台进程占用'
      }]
    }
  }];

  // Open Health Modal from device card
  await openHealthModal('mobile-dev-001');

  assert.equal(isAnyModalOpen(), true);
  assert.equal(getActiveModalId(), 'deviceHealthModal');
  assert.match(elements.get('healthModalTitle').innerText, /移动测试设备/);
  assert.match(elements.get('healthModalSubtitle').innerText, /mobile-dev-001/);
  assert.match(elements.get('healthModalStatusBadge').innerText, /异常/);
  assert.equal(elements.get('healthModalStatusBadge').title, 'DEGRADED');
  assert.match(elements.get('healthModalReasonsList').innerHTML, /memory_high/);
  assert.match(elements.get('healthModalReasonsList').innerHTML, /内存使用率过高/);
  assert.match(elements.get('healthModalFactsGrid').innerHTML, /运行时间 \(Uptime\)/);
  assert.match(elements.get('healthModalFactsGrid').innerHTML, /2 小时/);
  assert.doesNotMatch(elements.get('healthModalFactsGrid').innerHTML, /0 \/ 0 MiB/);
  assert.doesNotMatch(elements.get('healthModalFactsGrid').innerHTML, /0\.0 \/ 0 GiB/);
  assert.match(elements.get('healthModalFactsGrid').innerHTML, /内存使用率[\s\S]*>-<\/div>/);
  assert.match(elements.get('healthModalFactsGrid').innerHTML, /磁盘使用率[\s\S]*>-<\/div>/);

  // Close Health Modal
  closeHealthModal();
  assert.equal(isAnyModalOpen(), false);
});

test('device detail view implements mobile responsive rules (tabs scroll, bottom nav, danger zone stacked)', async () => {
  const css = await loadCSS();
  const html = await loadHTML();

  // 1. CSS rules for detail tabs horizontal scrolling without breaking container
  assert.match(css, /\.detail-tab-nav\s*\{[^}]*overflow-x:\s*auto/, 'detail-tab-nav must enable horizontal scroll');
  assert.match(css, /\.detail-tab-nav\s*\{[^}]*white-space:\s*nowrap/, 'detail-tab-nav must prevent line wraps');
  assert.match(css, /\.detail-tab\s*\{[^}]*flex-shrink:\s*0/, 'detail-tab must have flex-shrink: 0');

  // 2. CSS rules for mobile bottom nav and hiding total count badge on mobile <= 640px
  assert.match(css, /@media\s*\(\s*max-width:\s*768px\s*\)[\s\S]*\.mobile-bottom-nav\s*\{/, 'mobile-bottom-nav must activate at <= 768px');
  assert.match(css, /@media\s*\(\s*max-width:\s*640px\s*\)[\s\S]*\.devices-total-count/, 'devices-total-count must collapse cleanly on mobile');

  // 3. CSS rules for danger-zone responsive stacking on mobile
  assert.match(css, /\.danger-zone-row/, 'CSS must declare .danger-zone-row');
  assert.match(css, /@media\s*\(\s*max-width:\s*640px\s*\)[\s\S]*\.danger-zone-row\s*\{[^}]*flex-direction:\s*column/, 'danger-zone-row must stack vertically on mobile <= 640px');

  // 4. HTML verification: detail-tab-nav does not have hardcoded conflicting inline styles
  assert.doesNotMatch(html, /<div class="detail-tab-nav" style="[^"]*display:\s*flex/, 'index.html detail-tab-nav must rely on CSS class instead of inline styles');
});
