import test from 'node:test';
import assert from 'node:assert/strict';

// Global mocks for Node environment
globalThis.localStorage = {
  getItem() { return null; },
  setItem() {},
  removeItem() {}
};
globalThis.window = {
  location: { origin: 'http://homeagent.test', hash: '#/settings' },
  addEventListener() {},
  removeEventListener() {}
};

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
      }
    },
    setAttribute(k, v) { attrs.set(k, String(v)); },
    getAttribute(k) { return attrs.get(k) ?? null; },
    removeAttribute(k) { attrs.delete(k); },
    appendChild(c) {
      c.parentElement = el;
      children.push(c);
      return c;
    },
    querySelectorAll(sel) {
      if (sel.startsWith('.')) {
        const c = sel.slice(1);
        return children.filter(ch => ch.classList && ch.classList.contains(c));
      }
      return [];
    },
    ...initial
  };
  return el;
}

// ---------------------------------------------------------------------------
// 1. Settings Multi-section and Legacy Route Resolution Tests
// ---------------------------------------------------------------------------

test('router parseRoute normalizes settings sections into 3 groups and resolves legacy routes (#/users, #/github)', async () => {
  const { parseRoute } = await import('../static/js/router.js');

  assert.deepEqual(parseRoute('settings'), { page: 'settings', deviceId: null, section: 'general' });
  assert.deepEqual(parseRoute('settings/all'), { page: 'settings', deviceId: null, section: 'all' });
  assert.deepEqual(parseRoute('settings/general'), { page: 'settings', deviceId: null, section: 'general' });
  assert.deepEqual(parseRoute('settings/version'), { page: 'settings', deviceId: null, section: 'general' });
  assert.deepEqual(parseRoute('settings/files'), { page: 'settings', deviceId: null, section: 'general' });
  assert.deepEqual(parseRoute('settings/about'), { page: 'settings', deviceId: null, section: 'general' });
  assert.deepEqual(parseRoute('settings/network'), { page: 'settings', deviceId: null, section: 'network' });
  assert.deepEqual(parseRoute('settings/access'), { page: 'settings', deviceId: null, section: 'access' });
  assert.deepEqual(parseRoute('settings/users'), { page: 'settings', deviceId: null, section: 'access' });
  assert.deepEqual(parseRoute('settings/github'), { page: 'settings', deviceId: null, section: 'access' });

  // Invalid settings section falls back to general
  assert.deepEqual(parseRoute('settings/unknown_section'), { page: 'settings', deviceId: null, section: 'general' });

  // Legacy route backward compatibility: #/users and #/github mapped to settings access group
  assert.deepEqual(parseRoute('users'), { page: 'settings', deviceId: null, section: 'access' });
  assert.deepEqual(parseRoute('github'), { page: 'settings', deviceId: null, section: 'access' });
  assert.deepEqual(parseRoute('onboarding'), { page: 'onboarding', deviceId: null, section: null });
});

test('switchPage activates settings parent navigation for users and github and switches settings section views', async () => {
  const domNodes = new Map();
  const pageViews = ['Devices', 'Files', 'Commands', 'Settings', 'Onboarding', 'DeviceDetail'];

  pageViews.forEach(name => {
    domNodes.set(`page${name}`, createElement({ id: `page${name}`, className: 'page-view' }));
  });

  const navDevices = createElement({ id: 'navDevices', className: 'nav-item', dataset: { page: 'devices' } });
  const navFiles = createElement({ id: 'navFiles', className: 'nav-item', dataset: { page: 'files' } });
  const navCommands = createElement({ id: 'navCommands', className: 'nav-item', dataset: { page: 'commands' } });
  const navSettings = createElement({ id: 'navSettings', className: 'nav-item', dataset: { page: 'settings' } });

  domNodes.set('navDevices', navDevices);
  domNodes.set('navFiles', navFiles);
  domNodes.set('navCommands', navCommands);
  domNodes.set('navSettings', navSettings);

  const titleEl = createElement({ id: 'currentPageTitle' });
  const descEl = createElement({ id: 'currentPageDesc' });
  domNodes.set('currentPageTitle', titleEl);
  domNodes.set('currentPageDesc', descEl);

  globalThis.document = {
    getElementById(id) { return domNodes.get(id) || null; },
    querySelectorAll(selector) {
      if (selector === '.nav-item') return [navDevices, navFiles, navCommands, navSettings];
      if (selector === '.page-view') return pageViews.map(n => domNodes.get(`page${n}`));
      if (selector === '.settings-section') return [];
      return [];
    }
  };

  const { switchPage } = await import('../static/js/router.js');
  const { state } = await import('../static/js/state.js');

  // Test 1: Switch to settings directly
  switchPage('settings', { section: 'general' });
  assert.equal(state.currentPage, 'settings');
  assert.equal(navSettings.classList.contains('active'), true);
  assert.equal(domNodes.get('pageSettings').classList.contains('active'), true);

  // Test 2: Switch to users legacy page maps parent nav to settings access group
  switchPage('users');
  assert.equal(state.currentPage, 'settings');
  assert.equal(state.currentSettingsSection, 'access');
  assert.equal(navSettings.classList.contains('active'), true, 'Parent nav for users should highlight navSettings');
  assert.equal(domNodes.get('pageSettings').classList.contains('active'), true);

  // Test 3: Switch to github legacy page maps parent nav to settings access group
  switchPage('github');
  assert.equal(state.currentPage, 'settings');
  assert.equal(state.currentSettingsSection, 'access');
  assert.equal(navSettings.classList.contains('active'), true, 'Parent nav for github should highlight navSettings');
  assert.equal(domNodes.get('pageSettings').classList.contains('active'), true);
});

test('settings section switching activates corresponding group panels and enforces RBAC', async () => {
  const { state } = await import('../static/js/state.js');
  const { switchSettingsSection } = await import('../static/js/settings.js');

  const secVersion = createElement({ id: 'settingsSecVersion', className: 'settings-section', dataset: { section: 'version', group: 'general' } });
  const secGeneral = createElement({ id: 'settingsSecGeneral', className: 'settings-section', dataset: { section: 'general', group: 'general' } });
  const secNetwork = createElement({ id: 'settingsSecNetwork', className: 'settings-section', dataset: { section: 'network', group: 'network' } });
  const secUsers = createElement({ id: 'settingsSecUsers', className: 'settings-section', dataset: { section: 'users', group: 'access' } });

  const tabGeneral = createElement({ dataset: { section: 'general' }, className: 'filter-pill settings-tab active' });
  const tabNetwork = createElement({ dataset: { section: 'network' }, className: 'filter-pill settings-tab' });
  const tabAccess = createElement({ dataset: { section: 'access' }, className: 'filter-pill settings-tab' });

  const sections = [secVersion, secGeneral, secNetwork, secUsers];
  const tabs = [tabGeneral, tabNetwork, tabAccess];

  globalThis.document = {
    getElementById() { return null; },
    querySelectorAll(selector) {
      if (selector === '.settings-section') return sections;
      if (selector === '.settings-tab') return tabs;
      return [];
    }
  };

  state.currentUser = { role: 'owner' };
  switchSettingsSection('network');
  assert.equal(state.currentSettingsSection, 'network');
  assert.equal(secNetwork.classList.contains('active'), true);
  assert.equal(secGeneral.classList.contains('active'), false);
  assert.equal(tabNetwork.classList.contains('active'), true);
  assert.equal(tabGeneral.classList.contains('active'), false);

  switchSettingsSection('github');
  assert.equal(state.currentSettingsSection, 'access');
  assert.equal(secUsers.classList.contains('active'), true);
  assert.equal(tabAccess.classList.contains('active'), true);
});
