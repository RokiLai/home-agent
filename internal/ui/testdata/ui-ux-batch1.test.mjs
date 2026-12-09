import test from 'node:test';
import assert from 'node:assert/strict';
import { makeEl } from './helpers/dom-mock.mjs';

globalThis.window = { location: { origin: 'http://homeagent.test', hash: '#/devices' }, addEventListener() {} };
globalThis.localStorage = { getItem() { return null; }, setItem() {}, removeItem() {} };

function makeNode(extra = {}) {
  const listeners = new Map();
  const base = makeEl(extra);
  return {
    ...base,
    reset() { this.value = ''; },
    addEventListener(type, fn) {
      if (!listeners.has(type)) listeners.set(type, new Set());
      listeners.get(type).add(fn);
    },
    removeEventListener(type, fn) {
      listeners.get(type)?.delete(fn);
    },
    dispatch(type, evt = {}) {
      for (const fn of [...(listeners.get(type) || [])]) {
        fn({ target: this, preventDefault() {}, ...evt });
      }
    }
  };
}

function setupModalDOM(extraIds = []) {
  const map = new Map();
  const body = makeNode({ tagName: 'BODY', contains: () => true });
  const ids = [
    'currentPageTitle', 'toast', 'toastMsg', 'eventLogContainer',
    'confirmActionModal', 'confirmModalDialog', 'confirmModalTitle', 'confirmModalMessage',
    'confirmModalDetail', 'confirmModalTypeGroup', 'confirmModalExpectedText', 'confirmModalInput',
    'cancelConfirmModalBtn', 'closeConfirmModalBtn', 'confirmModalSubmitBtn',
    'changePasswordModal', 'changePasswordAlert', 'changePasswordForm', 'oldPasswordInput',
    'deviceShareModal', 'shareModalDeviceTitle', 'shareTargetUserSelect', 'shareModalAlert', 'deviceGrantsList',
    'deviceTransferModal', 'transferModalDeviceTitle', 'transferNewOwnerSelect', 'transferModalAlert',
    'createUserModal', 'createUserForm', 'createUserAlert', 'newUserNameInput',
    'resetUserPasswordModal', 'resetPasswordUsernameDisplay', 'resetUserNewPasswordInput', 'resetUserPasswordAlert',
    ...extraIds
  ];
  for (const id of ids) {
    const isModal = id.endsWith('Modal');
    const el = makeNode({
      id,
      className: isModal ? 'modal-backdrop hidden' : '',
      focus() { this.focused = true; },
      blur() { this.focused = false; }
    });
    map.set(id, el);
  }
  const backdrops = ids.filter(id => id.endsWith('Modal')).map(id => map.get(id));

  globalThis.window = { location: { origin: 'http://homeagent.test', hash: '#/devices' }, addEventListener() {} };
  globalThis.localStorage = { getItem() { return null; }, setItem() {}, removeItem() {} };
  globalThis.document = {
    body,
    activeElement: null,
    getElementById: id => map.get(id) || null,
    createElement: tag => makeNode({ tagName: tag.toUpperCase() }),
    querySelectorAll: sel => (sel === '.modal-backdrop' ? backdrops : [])
  };
  return { map, body };
}

test('device card links hostname to detail and places view-detail first with danger actions last', async () => {
  const { createDeviceCardHTML } = await import('../static/js/devices/render.js');
  const html = createDeviceCardHTML({
    id: 'dev/1',
    hostname: 'host-one.local',
    alias: '主节点',
    os: 'linux',
    arch: 'amd64',
    addresses: ['192.168.1.2'],
    sync_status: 'synced',
    sync_updated_at: '2026-01-01T12:00:00Z',
    connected: true,
    health: { status: 'healthy', reasons: [] }
  });

  assert.match(html, /<a href="#\/devices\/dev%2F1\/overview" class="device-hostname device-hostname-link has-alias"/);
  assert.match(html, /Linux • amd64/);

  const menuStart = html.indexOf('class="device-dropdown-menu');
  const menu = html.slice(menuStart);
  const positions = [
    menu.indexOf('btn-view-detail'),
    menu.indexOf('btn-menu-sync'),
    menu.indexOf('btn-menu-upgrade'),
    menu.indexOf('btn-menu-share'),
    menu.indexOf('btn-menu-transfer'),
    menu.indexOf('btn-menu-shutdown'),
    menu.indexOf('btn-menu-del')
  ];
  assert.ok(positions.every(p => p >= 0), 'all dropdown menu items must exist');
  for (let i = 1; i < positions.length; i++) {
    assert.ok(positions[i] > positions[i - 1], `menu item ${i} must appear after item ${i - 1}`);
  }
});

test('custom confirm modal requires exact device name for removal and guards batch sync/upgrade', async () => {
  const { map } = setupModalDOM(['btnSyncAll', 'syncAllIcon', 'syncAllBtnText', 'btnUpgradeAll', 'upgradeAllIcon', 'upgradeAllBtnText']);
  const { state } = await import('../static/js/state.js');
  const { deleteDevice, handleSyncAll, handleUpgradeAll } = await import('../static/js/devices/actions.js');
  const { closeAllModals, isAnyModalOpen } = await import('../static/js/modals.js');
  const savedState = { ...state };
  const requests = [];
  globalThis.fetch = async (url, opts = {}) => {
    requests.push({ url, method: opts.method || 'GET' });
    if (url.endsWith('/api/v2/system/version-status')) {
      return new Response(JSON.stringify({ agent: { status: 'available', snapshot_id: 'snap-1', latest_version: 'v0.7.0', device_summary: { offline: 0 } } }), { status: 200 });
    }
    if (url.endsWith('/api/v2/devices/upgrade-batch')) {
      return new Response(JSON.stringify({ target_version: 'v0.7.0', dispatched_count: 1, skipped_count: 0, failed_count: 0, device_results: [] }), { status: 202 });
    }
    if (url.endsWith('/api/v1/sync')) {
      return new Response(JSON.stringify({ commands: [{ id: 'c1' }] }), { status: 200 });
    }
    return new Response(JSON.stringify({ devices: [] }), { status: 200 });
  };

  try {
    state.isAuthenticated = true;
    state.currentPage = 'devices';
    state.devices = [{ id: 'dev-1', hostname: 'alpha.local', alias: '主机A', os: 'linux', addresses: [] }];
    const trigger = makeNode({ focus() { this.focused = true; } });
    const submitBtn = map.get('confirmModalSubmitBtn');
    const input = map.get('confirmModalInput');

    // 1. Delete cancelled after wrong typing -> 0 requests, focus restored
    const pCancel = deleteDevice('dev-1', 'alpha.local', '主机A', trigger);
    assert.equal(isAnyModalOpen(), true);
    assert.equal(input.focused, true);
    assert.equal(submitBtn.disabled, true);
    input.value = '主机B';
    input.dispatch('input');
    assert.equal(submitBtn.disabled, true);
    map.get('cancelConfirmModalBtn').dispatch('click');
    await pCancel;
    assert.equal(requests.length, 0);
    assert.equal(trigger.focused, true);
    assert.equal(isAnyModalOpen(), false);

    // 2. Delete confirmed with exact alias -> DELETE sent
    const pConfirm = deleteDevice('dev-1', 'alpha.local', '主机A', trigger);
    input.value = '主机A';
    input.dispatch('input');
    assert.equal(submitBtn.disabled, false);
    submitBtn.dispatch('click');
    await pConfirm;
    assert.equal(requests[0].method, 'DELETE');
    assert.match(requests[0].url, /\/api\/v1\/devices\/dev-1$/);

    // 3. handleSyncAll cancel vs confirm
    requests.length = 0;
    const pSyncCancel = handleSyncAll();
    assert.equal(submitBtn.disabled, false);
    map.get('closeConfirmModalBtn').dispatch('click');
    await pSyncCancel;
    assert.equal(requests.length, 0);

    const pSyncOk = handleSyncAll();
    submitBtn.dispatch('click');
    await pSyncOk;
    assert.equal(requests[0].url.endsWith('/api/v1/sync'), true);

    // 4. handleUpgradeAll cancel vs confirm
    requests.length = 0;
    const pUpCancel = handleUpgradeAll();
    await new Promise(r => setTimeout(r, 10));
    map.get('cancelConfirmModalBtn').dispatch('click');
    await pUpCancel;
    assert.equal(requests.filter(r => r.url.includes('upgrade-batch')).length, 0);

    const pUpOk = handleUpgradeAll();
    await new Promise(r => setTimeout(r, 10));
    submitBtn.dispatch('click');
    await pUpOk;
    assert.equal(requests.filter(r => r.url.includes('upgrade-batch')).length, 1);
  } finally {
    if (state.claimCountdownTimer) {
      clearInterval(state.claimCountdownTimer);
      state.claimCountdownTimer = null;
    }
    closeAllModals();
    Object.assign(state, savedState);
  }
});

test('onboarding detects newly enrolled devices, marks single-use token consumed, and resets on refresh', async () => {
  const { map } = setupModalDOM([
    'claimTokenStatusBar', 'claimTokenCountdown', 'installCommandCode',
    'dashboardInstallPreviewCode', 'onboardingFeedbackBanner', 'btnOnboardingNextDevice',
    'navOnboarding', 'pageOnboarding', 'adminMain'
  ]);
  const { state } = await import('../static/js/state.js');
  const { switchPage } = await import('../static/js/router.js');
  const { fetchDevices } = await import('../static/js/devices/actions.js');
  const { resetOnboardingWatch } = await import('../static/js/onboarding.js');
  const savedState = { ...state };

  let serverDevices = [{ id: 'dev-old', hostname: 'old-box', os: 'linux', arch: 'amd64', addresses: ['192.168.1.10'] }];
  let tokenSeq = 0;
  globalThis.fetch = async (url) => {
    if (url.endsWith('/api/v1/enrollment-tokens')) {
      tokenSeq++;
      return new Response(JSON.stringify({
        token: `claim-tok-${tokenSeq}`,
        expires_at: new Date(Date.now() + 600_000).toISOString()
      }), { status: 200 });
    }
    if (url.endsWith('/api/v1/devices')) {
      return new Response(JSON.stringify({ devices: serverDevices, server_hash: 'abc12345' }), { status: 200 });
    }
    return new Response(JSON.stringify({}), { status: 200 });
  };

  try {
    state.isAuthenticated = true;
    state.currentUser = { id: 'u1', username: 'owner', role: 'owner', permissions: ['*'] };
    state.devices = [];
    state.devicesLoaded = false;
    state.currentClaimToken = '';
    resetOnboardingWatch();

    switchPage('onboarding');
    await new Promise(r => setTimeout(r, 15));
    assert.equal(state.currentClaimToken, 'claim-tok-1');

    // First fetch adopts baseline without false positive
    await fetchDevices();
    assert.equal(state.claimTokenConsumed, false);
    assert.equal(state.onboardingDetectedDevices.length, 0);
    assert.equal(map.get('onboardingFeedbackBanner').classList.contains('is-waiting'), true);

    // Second fetch sees a new device
    serverDevices = [
      ...serverDevices,
      { id: 'dev-new', hostname: 'mac-mini', alias: '桌面 Mac', os: 'darwin', arch: 'arm64', addresses: ['192.168.1.88'] }
    ];
    await fetchDevices();
    assert.equal(state.claimTokenConsumed, true);
    assert.equal(state.onboardingDetectedDevices.length, 1);
    assert.equal(map.get('claimTokenStatusBar').classList.contains('is-consumed'), true);
    assert.match(map.get('claimTokenCountdown').textContent, /已被新设备使用/);
    const banner = map.get('onboardingFeedbackBanner');
    assert.equal(banner.classList.contains('is-detected'), true);
    assert.match(banner.innerHTML, /桌面 Mac/);
    assert.match(banner.innerHTML, /#\/devices\/dev-new\/overview/);
    assert.match(map.get('toastMsg').innerText, /桌面 Mac/);

    // Refresh via next-device button resets watch & issues new token
    map.get('btnOnboardingNextDevice').dispatch('click');
    await new Promise(r => setTimeout(r, 15));
    assert.equal(state.currentClaimToken, 'claim-tok-2');
    assert.equal(state.claimTokenConsumed, false);
    assert.equal(state.onboardingDetectedDevices.length, 0);
    assert.equal(banner.classList.contains('is-waiting'), true);
  } finally {
    if (state.claimCountdownTimer) {
      clearInterval(state.claimCountdownTimer);
      state.claimCountdownTimer = null;
    }
    resetOnboardingWatch();
    Object.assign(state, savedState);
  }
});

test('showToast styles/durations and dashboard/commands skip redundant innerHTML writes', async () => {
  const { map } = setupModalDOM([
    'dashboardHealthStatsSummary', 'dashboardActionableList', 'dashboardRecentCommandsList',
    'commandsTableBody', 'commandCount'
  ]);
  const { showToast } = await import('../static/js/utils.js');
  const { renderDashboardFocus } = await import('../static/js/devices/render.js');
  const { fetchCommands } = await import('../static/js/commands.js');
  const { state } = await import('../static/js/state.js');
  const savedState = { ...state };
  const originalSetTimeout = globalThis.setTimeout;
  const scheduled = [];
  globalThis.setTimeout = (fn, ms) => { scheduled.push({ fn, ms }); return scheduled.length; };

  try {
    const toast = map.get('toast');
    showToast('操作成功', 'success');
    assert.equal(toast.classList.contains('toast-success'), true);
    assert.equal(toast.role, 'status');
    assert.equal(scheduled.at(-1).ms, 2600);

    showToast('需要注意', 'warn');
    assert.equal(toast.classList.contains('toast-warn'), true);
    assert.equal(toast.classList.contains('toast-success'), false);
    assert.equal(scheduled.at(-1).ms, 4000);

    showToast('发生错误', 'error');
    assert.equal(toast.classList.contains('toast-error'), true);
    assert.equal(toast.role, 'alert');
    assert.equal(scheduled.at(-1).ms, 5000);

    let focusWrites = 0;
    const actionable = map.get('dashboardActionableList');
    let aHtml = '';
    Object.defineProperty(actionable, 'innerHTML', {
      get: () => aHtml,
      set: v => { focusWrites++; aHtml = v; }
    });
    state.devices = [{ id: 'd1', hostname: 'n1', health: { status: 'offline', reasons: [{ summary: '离线' }] } }];
    state.recentCommands = [];
    renderDashboardFocus();
    renderDashboardFocus();
    assert.equal(focusWrites, 1);

    let cmdWrites = 0;
    const tbody = map.get('commandsTableBody');
    let cHtml = '';
    Object.defineProperty(tbody, 'innerHTML', {
      get: () => cHtml,
      set: v => { cmdWrites++; cHtml = v; }
    });
    globalThis.fetch = async () => new Response(JSON.stringify({
      commands: [{ id: 'c1', device_id: 'd1', kind: 'sync', status: 'succeeded', created_at: '2026-01-01T12:00:00Z' }]
    }), { status: 200 });
    await fetchCommands();
    await fetchCommands();
    assert.equal(cmdWrites, 1);
  } finally {
    globalThis.setTimeout = originalSetTimeout;
    Object.assign(state, savedState);
  }
});

test('unified modal manager governs all modals, restores focus, and closes only on backdrop click', async () => {
  const { map, body } = setupModalDOM();
  const { bindModalBackdropClose, closeAllModals, isAnyModalOpen, getActiveModalId } = await import('../static/js/modals.js');
  const { openChangePasswordModal } = await import('../static/js/auth.js');
  const { openCreateUserModal, openResetUserPasswordModal } = await import('../static/js/users.js');
  const { openDeviceShareModal, openDeviceTransferModal } = await import('../static/js/devices/actions-grants.js');
  const { state } = await import('../static/js/state.js');
  const savedState = { ...state };
  globalThis.fetch = async () => new Response(JSON.stringify({ users: [], grants: [] }), { status: 200 });

  try {
    state.currentUser = { id: 'u1', username: 'owner', role: 'owner', permissions: ['*'] };
    bindModalBackdropClose();

    const trigger = makeNode({ focus() { this.focused = true; } });
    openChangePasswordModal(trigger);
    assert.equal(isAnyModalOpen(), true);
    assert.equal(getActiveModalId(), 'changePasswordModal');
    assert.equal(body.classList.contains('modal-open'), true);

    // Singleton conflict rejects second modal
    openCreateUserModal(trigger);
    assert.equal(getActiveModalId(), 'changePasswordModal');
    assert.equal(map.get('createUserModal').classList.contains('hidden'), true);

    // Click inside dialog does NOT close; click on backdrop closes & restores focus
    const pwdBackdrop = map.get('changePasswordModal');
    pwdBackdrop.dispatch('click', { target: map.get('changePasswordForm') });
    assert.equal(isAnyModalOpen(), true);
    pwdBackdrop.dispatch('click', { target: pwdBackdrop });
    assert.equal(isAnyModalOpen(), false);
    assert.equal(body.classList.contains('modal-open'), false);
    assert.equal(trigger.focused, true);

    // Verify remaining 4 modals register & close cleanly via backdrop
    openCreateUserModal(trigger);
    assert.equal(getActiveModalId(), 'createUserModal');
    map.get('createUserModal').dispatch('click', { target: map.get('createUserModal') });
    assert.equal(isAnyModalOpen(), false);

    openResetUserPasswordModal('u2', 'alice', trigger);
    assert.equal(getActiveModalId(), 'resetUserPasswordModal');
    map.get('resetUserPasswordModal').dispatch('click', { target: map.get('resetUserPasswordModal') });
    assert.equal(isAnyModalOpen(), false);

    await openDeviceShareModal('dev-1', 'host-1', trigger);
    assert.equal(getActiveModalId(), 'deviceShareModal');
    map.get('deviceShareModal').dispatch('click', { target: map.get('deviceShareModal') });
    assert.equal(isAnyModalOpen(), false);

    await openDeviceTransferModal('dev-1', 'host-1', trigger);
    assert.equal(getActiveModalId(), 'deviceTransferModal');
    map.get('deviceTransferModal').dispatch('click', { target: map.get('deviceTransferModal') });
    assert.equal(isAnyModalOpen(), false);
  } finally {
    if (state.claimCountdownTimer) {
      clearInterval(state.claimCountdownTimer);
      state.claimCountdownTimer = null;
    }
    closeAllModals();
    Object.assign(state, savedState);
  }
});
