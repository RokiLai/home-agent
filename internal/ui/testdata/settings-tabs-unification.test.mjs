import test from 'node:test';
import assert from 'node:assert/strict';
import { readIndexHTML } from './helpers/assets.mjs';

globalThis.localStorage = {
  getItem() { return null; },
  setItem() {},
  removeItem() {}
};

globalThis.fetch = async () => ({
  ok: true,
  json: async () => ({})
});

test('index.html contract: primary-nav and mobileBottomNav hold 4 core navs without dashboard or sidebar', async () => {
  const html = await readIndexHTML();

  const primaryMatch = html.match(/<nav class="primary-nav"[^>]*>([\s\S]*?)<\/nav>/i);
  assert.ok(primaryMatch, 'primary-nav must exist in index.html');
  const primaryNav = primaryMatch[1];

  const mobileMatch = html.match(/<nav id="mobileBottomNav"[^>]*>([\s\S]*?)<\/nav>/i);
  assert.ok(mobileMatch, 'mobileBottomNav must exist in index.html');
  const mobileNav = mobileMatch[1];

  for (const disallowed of ['navDashboard', 'navOnboarding', 'navGithub', 'navUsers', 'href="#/github"', 'href="#/users"']) {
    assert.equal(primaryNav.includes(disallowed), false, `primary-nav must not contain ${disallowed}`);
    assert.equal(mobileNav.includes(disallowed), false, `mobileBottomNav must not contain ${disallowed}`);
  }

  for (const id of ['navDevices', 'navFiles', 'navCommands', 'navSettings']) {
    assert.ok(primaryNav.includes(`id="${id}"`), `primary-nav must contain ${id}`);
  }
  for (const id of ['mobileNavDevices', 'mobileNavFiles', 'mobileNavCommands', 'mobileNavSettings']) {
    assert.ok(mobileNav.includes(`id="${id}"`), `mobileBottomNav must contain ${id}`);
  }
});

test('index.html contract: settings tab bar unifies into 3 tabs without isolated route jumps', async () => {
  const html = await readIndexHTML();

  const tabNavMatch = html.match(/<div class="[^"]*settings-tab-nav[^"]*"[^>]*>([\s\S]*?)<\/div>/i);
  assert.ok(tabNavMatch, 'settings-tab-nav must exist in index.html');
  const tabNavContent = tabNavMatch[1];

  assert.equal(/location\.hash\s*=\s*['"]#\/users['"]/i.test(tabNavContent), false);
  assert.equal(/location\.hash\s*=\s*['"]#\/github['"]/i.test(tabNavContent), false);

  for (const tab of [
    { section: 'general', hash: '#/settings/general' },
    { section: 'network', hash: '#/settings/network' },
    { section: 'access', hash: '#/settings/access' }
  ]) {
    const pattern = new RegExp(`data-section="${tab.section}"[\\s\\S]*?location\\.hash\\s*=\\s*['"]${tab.hash.replace('/', '\\/')}['"]`, 'i');
    assert.ok(pattern.test(tabNavContent), `settings tab "${tab.section}" must target ${tab.hash}`);
  }

  assert.ok(/id="settingsTabAccess"[^>]*\bhidden\b|\bhidden\b[^>]*id="settingsTabAccess"/i.test(tabNavContent), 'settingsTabAccess must initially have hidden class');
});

test('index.html contract: settings sections container holds users and github under access group', async () => {
  const html = await readIndexHTML();

  assert.equal(/<section id="pageGithub" class="page-view"/i.test(html), false);
  assert.equal(/<section id="pageUsers" class="page-view"/i.test(html), false);

  const pageSettingsMatch = html.match(/<section id="pageSettings" class="page-view">([\s\S]*?)<\/section>\s*<\/main>/i);
  assert.ok(pageSettingsMatch, 'pageSettings must exist');
  const containerContent = pageSettingsMatch[1];

  assert.ok(containerContent.includes('id="settingsSecUsers"'), 'settingsSecUsers must be inside pageSettings');
  assert.ok(containerContent.includes('id="settingsSecGithub"'), 'settingsSecGithub must be inside pageSettings');

  for (const subId of [
    'pageUsers', 'pageGithub', 'usersTableBody', 'githubCardBody',
    'githubLoading', 'githubConnected', 'githubDisconnected',
    'btnGithubLogin', 'btnGithubDisconnect', 'githubDeviceMatrix'
  ]) {
    assert.ok(containerContent.includes(`id="${subId}"`), `settings-container must retain sub-id="${subId}"`);
  }
});

test('router contract: parseRoute normalizes settings sections and maps legacy #/users & #/github', async () => {
  const { parseRoute } = await import('../static/js/router.js');

  assert.deepEqual(parseRoute('#/settings'), { page: 'settings', deviceId: null, section: 'general' });
  assert.deepEqual(parseRoute('#/settings/all'), { page: 'settings', deviceId: null, section: 'all' });
  assert.deepEqual(parseRoute('#/settings/general'), { page: 'settings', deviceId: null, section: 'general' });
  assert.deepEqual(parseRoute('#/settings/version'), { page: 'settings', deviceId: null, section: 'general' });
  assert.deepEqual(parseRoute('#/settings/files'), { page: 'settings', deviceId: null, section: 'general' });
  assert.deepEqual(parseRoute('#/settings/about'), { page: 'settings', deviceId: null, section: 'general' });
  assert.deepEqual(parseRoute('#/settings/network'), { page: 'settings', deviceId: null, section: 'network' });
  assert.deepEqual(parseRoute('#/settings/access'), { page: 'settings', deviceId: null, section: 'access' });
  assert.deepEqual(parseRoute('#/settings/users'), { page: 'settings', deviceId: null, section: 'access' });
  assert.deepEqual(parseRoute('#/settings/github'), { page: 'settings', deviceId: null, section: 'access' });
  assert.deepEqual(parseRoute('#/settings/unknownSection'), { page: 'settings', deviceId: null, section: 'general' });
  assert.deepEqual(parseRoute('#/users'), { page: 'settings', deviceId: null, section: 'access' });
  assert.deepEqual(parseRoute('#/github'), { page: 'settings', deviceId: null, section: 'access' });
});

test('settings contract: switchSettingsSection toggles grouped sections and enforces RBAC non-owner fallback', async () => {
  const { state } = await import('../static/js/state.js');
  const { switchSettingsSection } = await import('../static/js/settings.js');

  const createFakeEl = (id, section, group) => {
    const set = new Set();
    return {
      id,
      dataset: { section, group },
      classList: {
        add(n) { set.add(n); },
        remove(n) { set.delete(n); },
        contains(n) { return set.has(n); }
      }
    };
  };

  const secVersion = createFakeEl('settingsSecVersion', 'version', 'general');
  const secGeneral = createFakeEl('settingsSecGeneral', 'general', 'general');
  const secNetwork = createFakeEl('settingsSecNetwork', 'network', 'network');
  const secUsers = createFakeEl('settingsSecUsers', 'users', 'access');
  const secGithub = createFakeEl('settingsSecGithub', 'github', 'access');
  const tabGeneral = createFakeEl('tabGeneral', 'general');
  const tabNetwork = createFakeEl('tabNetwork', 'network');
  const tabAccess = createFakeEl('tabAccess', 'access');

  const allSections = [secVersion, secGeneral, secNetwork, secUsers, secGithub];
  const allTabs = [tabGeneral, tabNetwork, tabAccess];

  globalThis.document = {
    getElementById: () => null,
    querySelectorAll: (sel) => {
      if (sel === '.settings-section') return allSections;
      if (sel === '.settings-tab') return allTabs;
      return [];
    }
  };

  state.currentUser = { role: 'owner' };
  switchSettingsSection('access');
  assert.equal(state.currentSettingsSection, 'access');
  assert.equal(secUsers.classList.contains('active'), true);
  assert.equal(secGithub.classList.contains('active'), true);
  assert.equal(secGeneral.classList.contains('active'), false);
  assert.equal(tabAccess.classList.contains('active'), true);

  state.currentUser = { role: 'viewer' };
  switchSettingsSection('users');
  assert.equal(state.currentSettingsSection, 'general');
  assert.equal(secVersion.classList.contains('active'), true);
  assert.equal(secGeneral.classList.contains('active'), true);
  assert.equal(secUsers.classList.contains('active'), false);
  assert.equal(secGithub.classList.contains('active'), false);
  assert.equal(tabGeneral.classList.contains('active'), true);
});
