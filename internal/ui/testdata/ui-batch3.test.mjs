import test from 'node:test';
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';

function makeClassList(initial = '') {
  const set = new Set(String(initial).split(/\s+/).filter(Boolean));
  return {
    add(...names) { names.forEach(n => set.add(n)); },
    remove(...names) { names.forEach(n => set.delete(n)); },
    toggle(name, force) {
      if (force === undefined) {
        if (set.has(name)) set.delete(name);
        else set.add(name);
        return set.has(name);
      }
      if (force) set.add(name);
      else set.delete(name);
      return Boolean(force);
    },
    contains(n) { return set.has(n); }
  };
}

function makeEl(extra = {}) {
  const listeners = new Map();
  return {
    id: '',
    tagName: 'DIV',
    value: '',
    defaultValue: '',
    checked: false,
    defaultChecked: false,
    disabled: false,
    innerHTML: '',
    innerText: '',
    textContent: '',
    title: '',
    href: '',
    hidden: false,
    style: {},
    dataset: {},
    children: [],
    classList: makeClassList(extra.className || ''),
    addEventListener(type, fn) { listeners.set(type, fn); },
    dispatch(type, evt) { const fn = listeners.get(type); if (fn) return fn(evt); },
    focus() {},
    setAttribute(k, v) { this[k] = String(v); },
    removeAttribute(k) { delete this[k]; },
    querySelectorAll() { return []; },
    querySelector() { return null; },
    contains() { return false; },
    replaceChildren(...items) { this.children = [...items]; },
    append(...items) { this.children.push(...items); },
    insertBefore(item) { this.children.unshift(item); },
    removeChild(item) { this.children = this.children.filter(c => c !== item); },
    ...extra
  };
}

test('single files.js module specifier in app.js and style.css defines router-monitor/device variables', async () => {
  const appSource = await readFile(new URL('../static/js/app.js', import.meta.url), 'utf8');
  const settingsSource = await readFile(new URL('../static/js/settings.js', import.meta.url), 'utf8');
  assert.match(appSource, /from '\.\/files\.js';/);
  assert.doesNotMatch(appSource, /files\.js\?v=/);
  assert.match(settingsSource, /from '\.\/files\.js';/);

  const css = await readFile(new URL('../static/style.css', import.meta.url), 'utf8');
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

test('Device detail health facts, SSH grants loading, and safe input preservation without cross-device bleed or frozen polling', async () => {
  const container = makeEl({ id: 'deviceDetailContainer' });
  const titleEl = makeEl({ id: 'deviceDetailTitle' });
  const badgeEl = makeEl({ id: 'deviceDetailBadge' });
  const grantsEl = makeEl({ id: 'deviceDetailGrantsList', dataset: { deviceId: 'dev-b' } });

  let dynamicInputs = [];
  const docMap = new Map([
    ['deviceDetailContainer', container],
    ['deviceDetailTitle', titleEl],
    ['deviceDetailBadge', badgeEl],
    ['deviceDetailGrantsList', grantsEl]
  ]);
  globalThis.window = { location: { origin: 'http://homeagent.test' } };
  globalThis.localStorage = { getItem() { return null; } };
  globalThis.document = {
    activeElement: null,
    getElementById: id => docMap.get(id) || dynamicInputs.find(i => i.id === id) || null,
    querySelectorAll: () => []
  };
  container.querySelectorAll = () => dynamicInputs;
  container.contains = el => dynamicInputs.includes(el);

  const { state } = await import('../static/js/state.js');
  const { renderDeviceDetailView } = await import('../static/js/devices/render.js');
  const { loadDeviceDetailGrants } = await import('../static/js/devices/actions.js');
  globalThis.window.loadDeviceDetailGrants = loadDeviceDetailGrants;

  state.devices = [
    {
      id: 'dev-a',
      hostname: 'alpha',
      ssh_user: 'root',
      ssh_port: 2222,
      can_edit_ssh_port: true,
      addresses: ['192.0.2.1'],
      health: {
        status: 'degraded',
        reasons: [{ summary: 'CPU high', suggested_action: 'Inspect top' }],
        facts: {
          observed_at: '2026-12-04T10:00:00Z',
          logical_cpu_count: 8,
          load_1: 2.5,
          memory_total_bytes: 16 * 1024 ** 3,
          memory_available_bytes: 4 * 1024 ** 3,
          disk_total_bytes: 100 * 1024 ** 3,
          disk_available_bytes: 25 * 1024 ** 3
        }
      }
    },
    {
      id: 'dev-b',
      hostname: 'beta',
      ssh_user: 'admin',
      ssh_port: 22,
      can_edit_ssh_port: true,
      addresses: ['192.0.2.2']
    }
  ];

  // Health tab uses real health.facts and suggested_action.
  renderDeviceDetailView('dev-a', 'health');
  assert.match(container.innerHTML, /Inspect top/);
  assert.match(container.innerHTML, /8 核 · Load 2\.50/);
  assert.match(container.innerHTML, /75%/);

  // Settings tab: untouched default input must NOT block polling; dirty input blocks polling only on same device; switching device resets inputs.
  renderDeviceDetailView('dev-a', 'settings');
  const untouchedPort = makeEl({ id: 'sshPortInput', type: 'number', value: '2222', defaultValue: '2222' });
  dynamicInputs = [untouchedPort];
  const pollingAllowed = renderDeviceDetailView('dev-a', 'settings', { isPolling: true });
  assert.equal(pollingAllowed, true, 'untouched default inputs must not freeze polling');

  const dirtyPort = makeEl({ id: 'sshPortInput', type: 'number', value: '3333', defaultValue: '2222' });
  dynamicInputs = [dirtyPort];
  const pollingPaused = renderDeviceDetailView('dev-a', 'settings', { isPolling: true });
  assert.equal(pollingPaused, false, 'user-modified input should pause polling while active');

  // Switch to dev-b: must NOT overwrite dev-b's port 22 with dev-a's 3333.
  renderDeviceDetailView('dev-b', 'settings');
  assert.match(container.innerHTML, /value="22"/);
  assert.equal(docMap.get('sshPortInput'), undefined);

  // SSH tab loads grants via /grants endpoint.
  let fetchedURL = '';
  globalThis.fetch = async (url) => {
    fetchedURL = url;
    return new Response(JSON.stringify({ grants: [{ user_id: 'u-2', username: 'alice', level: 'operate' }] }), {
      status: 200,
      headers: { 'Content-Type': 'application/json' }
    });
  };
  renderDeviceDetailView('dev-b', 'ssh');
  await new Promise(r => setTimeout(r, 10));
  assert.match(fetchedURL, /\/api\/v1\/devices\/dev-b\/grants$/);
  assert.match(grantsEl.innerHTML, /alice/);
});

test('Device card .gh-sync-check toggles PATCH and reverts on failure; sync/upgrade/transfer/version/polling/router-monitor regressions', async () => {
  const toastEl = makeEl({ id: 'toast' });
  const toastMsg = makeEl({ id: 'toastMsg' });
  const logContainer = makeEl({ id: 'eventLogContainer' });
  const btnUpgradeAll = makeEl({ id: 'btnUpgradeAll' });
  const btnSyncAll = makeEl({ id: 'btnSyncAll' });
  const versionRefreshBtn = makeEl({ id: 'versionRefreshBtn' });
  const serverCurrentVersion = makeEl({ id: 'serverCurrentVersion' });
  const serverLatestVersion = makeEl({ id: 'serverLatestVersion' });
  const aboutServerVersion = makeEl({ id: 'aboutServerVersion' });
  const agentLatestVersion = makeEl({ id: 'agentLatestVersion' });
  const serverUpgradeBtn = makeEl({ id: 'serverUpgradeBtn' });
  const transferSelect = makeEl({ id: 'transferNewOwnerSelect', value: 'u-new' });
  const timelineEl = makeEl({ id: 'routerMonitorTimeline' });
  const recoveryNoticeEl = makeEl({ id: 'routerMonitorRecoveryNotice' });
  const statusEl = makeEl({ id: 'routerMonitorStatus' });
  const updatedEl = makeEl({ id: 'routerMonitorUpdated' });
  const checksEl = makeEl({ id: 'routerMonitorChecks' });
  const refreshEl = makeEl({ id: 'routerMonitorRefresh' });

  const ghCheckbox = makeEl({ checked: false, dataset: { id: 'dev-1' } });
  const map = new Map([
    ['toast', toastEl], ['toastMsg', toastMsg], ['eventLogContainer', logContainer],
    ['btnUpgradeAll', btnUpgradeAll], ['btnSyncAll', btnSyncAll],
    ['versionRefreshBtn', versionRefreshBtn], ['serverCurrentVersion', serverCurrentVersion],
    ['serverLatestVersion', serverLatestVersion], ['aboutServerVersion', aboutServerVersion],
    ['agentLatestVersion', agentLatestVersion], ['serverUpgradeBtn', serverUpgradeBtn],
    ['transferNewOwnerSelect', transferSelect], ['routerMonitorTimeline', timelineEl],
    ['routerMonitorRecoveryNotice', recoveryNoticeEl], ['routerMonitorStatus', statusEl],
    ['routerMonitorUpdated', updatedEl], ['routerMonitorChecks', checksEl], ['routerMonitorRefresh', refreshEl]
  ]);

  globalThis.window = { location: { origin: 'http://homeagent.test' } };
  globalThis.localStorage = { getItem() { return null; } };
  globalThis.confirm = () => true;
  globalThis.document = {
    visibilityState: 'visible',
    activeElement: null,
    getElementById: id => map.get(id) || null,
    querySelectorAll: sel => (sel === '.gh-sync-check' ? [ghCheckbox] : []),
    createElement: tag => makeEl({ tagName: tag.toUpperCase() }),
    addEventListener() {},
    removeEventListener() {}
  };

  const { state } = await import('../static/js/state.js');
  const actions = await import('../static/js/devices/actions.js');
  const { loadVersionStatus } = await import('../static/js/settings.js');
  const { startPolling } = await import('../static/js/polling.js');
  const { openRouterMonitor, clearRouterMonitorView } = await import('../static/js/router-monitor.js');

  // 1. .gh-sync-check listener reverts on PATCH error.
  state.currentUser = { id: 'u1', username: 'owner', role: 'owner', permissions: [] };
  actions.attachDeviceCardEvents();
  globalThis.fetch = async () => new Response('forbidden', { status: 403 });
  ghCheckbox.checked = true;
  await ghCheckbox.dispatch('change', { target: ghCheckbox });
  assert.equal(ghCheckbox.checked, false, 'failed github sync PATCH must revert checkbox state');

  // 2. handleUpgradeAll surfaces 409 snapshot_expired_or_unknown as error instead of 0-device success.
  state.devices = [{ id: 'dev-1' }];
  globalThis.fetch = async (url) => {
    if (url.includes('/version-status')) {
      return new Response(JSON.stringify({ agent: { status: 'available', snapshot_id: 'snap-1', latest_version: 'v0.7.0' } }), { status: 200 });
    }
    return new Response(JSON.stringify({ error: 'snapshot_expired_or_unknown' }), { status: 409 });
  };
  await actions.handleUpgradeAll();
  assert.match(toastMsg.innerText, /全网升级失败/);

  // 3. handleSyncAll must not log "undefined" when /sync omits version field.
  globalThis.fetch = async (url) => {
    if (url.endsWith('/api/v1/sync')) {
      return new Response(JSON.stringify({ results: [{ id: 'dev-1', status: 'dispatched' }], commands: [{ id: 'c1' }] }), { status: 200 });
    }
    return new Response(JSON.stringify({ devices: [] }), { status: 200 });
  };
  await actions.handleSyncAll();
  assert.doesNotMatch(logContainer.children[0].innerHTML, /undefined/);

  // 4. handleTransferSubmit logs actual device ID rather than empty [].
  state.currentTransferDeviceId = 'dev-transfer-9';
  globalThis.fetch = async (url) => {
    if (url.includes('/transfer')) return new Response(JSON.stringify({ ok: true }), { status: 200 });
    return new Response(JSON.stringify({ devices: [] }), { status: 200 });
  };
  await actions.handleTransferSubmit();
  const transferLogHTML = logContainer.children.map(c => c.innerHTML).join('\n');
  assert.match(transferLogHTML, /设备 \[dev-transfer-9\] 所有权已转移至用户 \[u-new\]/);

  // 5. loadVersionStatus retains previous version labels on HTTP 429 rate-limit.
  globalThis.fetch = async () => new Response(JSON.stringify({
    server: { status: 'available', current_version: 'v0.6.72', latest_version: 'v0.6.73', update_state: 'update_available', upgrade_supported: true },
    agent: { status: 'available', latest_version: 'v0.6.30', device_summary: { update_available: 1 } }
  }), { status: 200 });
  await loadVersionStatus(true);
  assert.equal(serverCurrentVersion.textContent, 'v0.6.72');
  assert.equal(serverUpgradeBtn.disabled, false);

  globalThis.fetch = async () => new Response('too many requests', { status: 429 });
  await loadVersionStatus(true);
  assert.equal(serverCurrentVersion.textContent, 'v0.6.72', 'HTTP 429 must keep valid version info');
  assert.equal(agentLatestVersion.textContent, 'v0.6.30');

  // 6. polling skips fetchGitHubStatus for admin/viewer.
  let githubCalls = 0;
  state.isAuthenticated = true;
  state.currentPage = 'settings';
  state.currentSettingsSection = 'github';
  state.currentUser.role = 'admin';
  const poller = startPolling({
    state,
    fetchDevices: async () => {},
    fetchCommands: async () => {},
    fetchGitHubStatus: async () => { githubCalls++; },
    fetchUsersList: async () => {}
  }, { document: globalThis.document, setInterval: () => 1, clearInterval() {} });
  await poller.refresh({ force: true });
  assert.equal(githubCalls, 0);
  poller.stop();

  // 7. router-monitor ignores stale /events responses when page changes and clearRouterMonitorView clears timeline.
  state.currentUser.role = 'owner';
  state.currentPage = 'routerMonitor';
  let releaseEvents;
  globalThis.fetch = async (url) => {
    if (url.includes('/router-monitor/events')) {
      return new Promise(resolve => { releaseEvents = resolve; });
    }
    return new Response(JSON.stringify({ state: 'monitoring', snapshot: { mode: 'monitoring', checks: [] } }), { status: 200 });
  };
  const rmPromise = openRouterMonitor();
  await new Promise(r => setTimeout(r, 10));
  state.currentPage = 'dashboard';
  releaseEvents(new Response(JSON.stringify({
    items: [{ component: 'wan', display_status: '已恢复', description: 'late event' }]
  }), { status: 200 }));
  await rmPromise;
  assert.equal(timelineEl.children.length, 0, 'stale router-monitor events must not append after navigation');

  timelineEl.children.push(makeEl());
  clearRouterMonitorView();
  assert.equal(timelineEl.children.length, 0, 'clearRouterMonitorView must empty timeline');

  // 8. Late onboarding claim-token response arriving after logout or user switch must be discarded.
  const claimTokenCountdown = makeEl({ id: 'claimTokenCountdown' });
  const installCommandCode = makeEl({ id: 'installCommandCode' });
  const dashboardInstallPreviewCode = makeEl({ id: 'dashboardInstallPreviewCode' });
  const loginOverlay = makeEl({ id: 'loginOverlay' });
  const origGetElementById = globalThis.document.getElementById;
  const extraEls = new Map([
    ['claimTokenCountdown', claimTokenCountdown],
    ['installCommandCode', installCommandCode],
    ['dashboardInstallPreviewCode', dashboardInstallPreviewCode],
    ['loginOverlay', loginOverlay]
  ]);
  globalThis.document.getElementById = id => extraEls.get(id) || origGetElementById(id);

  const { fetchOrRefreshClaimToken } = await import('../static/js/onboarding.js');
  const { handleLogout } = await import('../static/js/auth.js');

  state.serverHost = '';
  state.isAuthenticated = true;
  state.authEpoch = 10;
  state.currentUser = { id: 'owner-a', username: 'owner-a', role: 'owner', permissions: ['*'] };
  state.currentClaimToken = '';
  state.claimTokenExpiresAt = null;
  if (state.claimCountdownTimer) {
    clearInterval(state.claimCountdownTimer);
    state.claimCountdownTimer = null;
  }

  let releaseEnroll;
  globalThis.fetch = async (url) => {
    if (url.endsWith('/api/v1/enrollment-tokens')) {
      return new Promise(resolve => { releaseEnroll = resolve; });
    }
    if (url.endsWith('/api/v1/auth/logout')) {
      return new Response(JSON.stringify({ success: true }), { status: 200 });
    }
    return new Response(JSON.stringify({}), { status: 200 });
  };

  const pendingClaim = fetchOrRefreshClaimToken();
  await new Promise(r => setTimeout(r, 10));
  await handleLogout();
  assert.equal(state.isAuthenticated, false);
  assert.equal(state.currentClaimToken, '');

  releaseEnroll(new Response(JSON.stringify({
    token: 'leaked-old-claim-token',
    expires_at: new Date(Date.now() + 900_000).toISOString()
  }), { status: 200, headers: { 'Content-Type': 'application/json' } }));

  const okAfterLogout = await pendingClaim;
  assert.equal(okAfterLogout, false, 'late enrollment response after logout must return false');
  assert.equal(state.currentClaimToken, '', 'late enrollment response must not restore claim token');
  assert.equal(state.claimTokenExpiresAt, null, 'late enrollment response must not restore expires_at');
  assert.equal(state.claimCountdownTimer, null, 'late enrollment response must not restart countdown timer');
  assert.equal(installCommandCode.innerText, '');
  assert.doesNotMatch(dashboardInstallPreviewCode.innerText, /leaked-old-claim-token/);

  // Case B: User A's in-flight claim token resolves after User B has logged in.
  state.isAuthenticated = true;
  state.authEpoch = 20;
  state.currentUser = { id: 'user-a', username: 'a', role: 'owner', permissions: ['*'] };
  let releaseUserAEnroll;
  globalThis.fetch = async (url) => {
    if (url.endsWith('/api/v1/enrollment-tokens')) {
      return new Promise(resolve => { releaseUserAEnroll = resolve; });
    }
    return new Response(JSON.stringify({}), { status: 200 });
  };
  const pendingUserA = fetchOrRefreshClaimToken();
  await new Promise(r => setTimeout(r, 10));
  state.authEpoch += 1;
  state.currentUser = { id: 'user-b', username: 'b', role: 'owner', permissions: ['*'] };
  state.currentClaimToken = 'user-b-active-token';
  releaseUserAEnroll(new Response(JSON.stringify({
    token: 'user-a-late-token',
    expires_at: new Date(Date.now() + 900_000).toISOString()
  }), { status: 200, headers: { 'Content-Type': 'application/json' } }));
  const okAfterSwitch = await pendingUserA;
  assert.equal(okAfterSwitch, false);
  assert.equal(state.currentClaimToken, 'user-b-active-token');

  // Case C: Stale 401 from User A after switching to User B must not invalidate User B's session.
  const { apiFetch } = await import('../static/js/api.js');
  loginOverlay.classList.add('hidden');
  state.isAuthenticated = true;
  state.authEpoch = 30;
  state.currentUser = { id: 'user-a', username: 'a', role: 'owner', permissions: ['*'] };
  state.currentClaimToken = '';
  let releaseUserA401;
  globalThis.fetch = async (url) => {
    if (url.endsWith('/api/v1/enrollment-tokens')) {
      return new Promise(resolve => { releaseUserA401 = resolve; });
    }
    return new Response(JSON.stringify({}), { status: 200 });
  };
  const pendingUserA401 = fetchOrRefreshClaimToken();
  await new Promise(r => setTimeout(r, 10));

  state.authEpoch = 31;
  state.isAuthenticated = true;
  state.currentUser = { id: 'user-b', username: 'b', role: 'owner', permissions: ['*'] };
  state.currentClaimToken = 'user-b-session-token';
  loginOverlay.classList.add('hidden');

  releaseUserA401(new Response('unauthorized', { status: 401 }));
  const okStale401 = await pendingUserA401;
  assert.equal(okStale401, false);
  assert.equal(state.isAuthenticated, true, 'stale 401 must not log out new session');
  assert.equal(state.authEpoch, 31, 'stale 401 must not bump new session authEpoch');
  assert.equal(state.currentClaimToken, 'user-b-session-token');
  assert.equal(loginOverlay.classList.contains('hidden'), true, 'stale 401 must not open login overlay');

  // Real 401 in the active session still triggers logout / login overlay.
  globalThis.fetch = async () => new Response('unauthorized', { status: 401 });
  await assert.rejects(apiFetch('/api/v1/devices'), /Unauthorized/);
  assert.equal(state.isAuthenticated, false);
  assert.equal(state.authEpoch, 32);
  assert.equal(loginOverlay.classList.contains('hidden'), false);
});
