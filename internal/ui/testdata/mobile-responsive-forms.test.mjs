import test from 'node:test';
import assert from 'node:assert/strict';

test('onboarding updates install commands across OS tabs and handles expired state', async () => {
  const installCode = { innerText: '' };
  const previewCode = { innerText: '' };
  const countdownEl = { textContent: '' };

  globalThis.window = { location: { origin: 'http://127.0.0.1:8888' } };
  globalThis.localStorage = { getItem() { return null; } };
  globalThis.document = {
    getElementById(id) {
      if (id === 'installCommandCode') return installCode;
      if (id === 'dashboardInstallPreviewCode') return previewCode;
      if (id === 'claimTokenCountdown') return countdownEl;
      return null;
    }
  };

  const { state } = await import('../static/js/state.js');
  const { updateInstallCommand, startClaimCountdown } = await import('../static/js/onboarding.js');

  state.currentClaimToken = 'test-claim-token-123';
  state.serverHost = 'http://127.0.0.1:8888';

  // Test macOS / Linux / OpenWrt tab
  state.activeOSTab = 'darwin';
  updateInstallCommand();
  assert.match(installCode.innerText, /curl -fsSL https:\/\/raw\.githubusercontent\.com\/RokiLai\/home-agent\/main\/scripts\/install\.sh/);
  assert.match(installCode.innerText, /HOMEAGENT_SERVER="http:\/\/127\.0\.0\.1:8888"/);
  assert.match(installCode.innerText, /HOMEAGENT_CLAIM_TOKEN="test-claim-token-123"/);

  // Test Windows tab
  state.activeOSTab = 'windows';
  updateInstallCommand();
  assert.match(installCode.innerText, /\$env:HOMEAGENT_SERVER="http:\/\/127\.0\.0\.1:8888"/);
  assert.match(installCode.innerText, /\$env:HOMEAGENT_CLAIM_TOKEN="test-claim-token-123"/);
  assert.match(installCode.innerText, /irm https:\/\/raw\.githubusercontent\.com\/RokiLai\/home-agent\/main\/scripts\/install\.ps1 \| iex/);

  // Test default server omission (shortest command)
  state.publicUrl = 'https://homeagent.rokilai.online';
  state.activeOSTab = 'darwin';
  updateInstallCommand();
  assert.match(installCode.innerText, /curl -fsSL https:\/\/raw\.githubusercontent\.com\/RokiLai\/home-agent\/main\/scripts\/install\.sh \| HOMEAGENT_CLAIM_TOKEN="test-claim-token-123" sh/);

  // Test custom publicUrl inclusion
  state.publicUrl = 'https://custom.myagent.org';
  state.activeOSTab = 'darwin';
  updateInstallCommand();
  assert.match(installCode.innerText, /HOMEAGENT_SERVER="https:\/\/custom\.myagent\.org" HOMEAGENT_CLAIM_TOKEN="test-claim-token-123"/);

  // Test countdown expired state
  state.claimTokenExpiresAt = new Date(Date.now() - 10000); // 10s in the past
  startClaimCountdown();
  assert.match(countdownEl.textContent, /凭据已过期/);
  if (state.claimCountdownTimer) clearInterval(state.claimCountdownTimer);
});

// ---------------------------------------------------------------------------
// 7. Settings Form Parameters & Password Validation Tests
// ---------------------------------------------------------------------------

test('settings form saves host and validates password change rules', async () => {
  const store = new Map();
  const inputEl = { value: '  http://192.168.1.100:8888/  ' };
  const oldPassEl = { value: 'old123' };
  const newPassEl = { value: 'short' };
  const confirmPassEl = { value: 'short' };
  const alertEl = {
    innerText: '',
    classList: {
      add() {},
      remove() {}
    }
  };

  globalThis.window = { location: { origin: 'http://127.0.0.1:8888' } };
  globalThis.localStorage = {
    getItem(k) { return store.get(k) || null; },
    setItem(k, v) { store.set(k, v); },
    removeItem(k) { store.delete(k); }
  };
  globalThis.document = {
    getElementById(id) {
      if (id === 'settingsServerUrlInput') return inputEl;
      if (id === 'oldPasswordInput') return oldPassEl;
      if (id === 'newPasswordInput') return newPassEl;
      if (id === 'confirmPasswordInput') return confirmPassEl;
      if (id === 'changePasswordAlert') return alertEl;
      return null;
    }
  };

  const { state } = await import('../static/js/state.js');
  const { saveSettingsForm, clearSettingsToken } = await import('../static/js/settings.js');
  const { handleChangePassword } = await import('../static/js/auth.js');

  // Save server host
  saveSettingsForm();
  assert.equal(store.get('homeagent_server_url'), 'http://192.168.1.100:8888');
  assert.equal(state.serverHost, 'http://192.168.1.100:8888');

  // Clear server host
  clearSettingsToken();
  assert.equal(store.has('homeagent_server_url'), false);
  assert.equal(state.serverHost, '');

  // Password change validation (< 6 chars)
  await handleChangePassword({ preventDefault() {} });
  assert.match(alertEl.innerText, /少于 6 位/);

  // Password mismatch
  newPassEl.value = 'newpass123';
  confirmPassEl.value = 'differentpass123';
  await handleChangePassword({ preventDefault() {} });
  assert.match(alertEl.innerText, /两次输入的新密码不一致/);
});

// ---------------------------------------------------------------------------
// 8. Device Card HTML Rendering with Long Names & Edge Cases
// ---------------------------------------------------------------------------

test('createDeviceCardHTML renders full information for edge cases', async () => {
  const { createDeviceCardHTML } = await import('../static/js/devices/render.js');

  const edgeDevice = {
    id: 'very-long-device-identifier-with-special-characters-xyz-998877',
    hostname: 'Very-Long-Enterprise-Server-Hostname-01.corp.internal',
    alias: '客厅主路由 / NAS 存储一体机',
    mac: '02:00:00:00:00:01',
    agent_version: 'v0.6.0',
    os: 'linux',
    arch: 'arm64',
    ssh_user: 'admin',
    ssh_port: 2222,
    addresses: ['10.0.0.15', '2001:db8:8207:1234:5678:9abc:def0:1234'],
    ddns_domain: 'nas.home.internal',
    sync_status: 'synced',
    applied_hash: 'abcdef1234567890abcdef1234567890',
    sync_updated_at: new Date(Date.now() - 30000).toISOString(),
    github_sync_enabled: true,
    github_status: 'synced',
    connected: true,
    health: {
      status: 'healthy',
      reasons: []
    }
  };

  const html = createDeviceCardHTML(edgeDevice);

  assert.match(html, /客厅主路由 \/ NAS 存储一体机/);
  assert.match(html, /Very-Long-Enterprise-Server-Hostname-01\.corp\.internal/);
  assert.match(html, /ssh -p 2222 admin@10\.0\.0\.15/);
  assert.match(html, /nas\.home\.internal/);
  assert.match(html, /02:00:00:00:00:01/);
  assert.match(html, /v0\.6\.0/);
  assert.match(html, /arm64/);
  assert.match(html, /HEALTHY/);
  assert.match(html, /btn-wake-device/);
  assert.match(html, /btn-shutdown-device/);
});

// ---------------------------------------------------------------------------
// 9. GitHub Sync Connected / Disconnected State & Matrix Rendering
// ---------------------------------------------------------------------------

test('renderGitHubStatus and renderGitHubDeviceMatrix handle authentication states', async () => {
  const elements = new Map([
    ['githubLoading', { classList: { add() {}, remove() {} } }],
    ['githubConnected', { classList: { add() {}, remove() {}, contains() { return false; } } }],
    ['githubDisconnected', { classList: { add() {}, remove() {}, contains() { return false; } } }],
    ['githubUsername', { innerText: '' }],
    ['githubTokenHint', { innerText: '' }],
    ['githubSyncedCount', { innerText: '' }],
    ['githubTotalCount', { innerText: '' }],
    ['githubAvatar', { src: '', classList: { add() {}, remove() {} } }],
    ['githubAvatarFallback', { classList: { add() {}, remove() {} } }],
    ['githubDeviceMatrix', { innerHTML: '', appendChild(c) { this.children = this.children || []; this.children.push(c); } }]
  ]);

  globalThis.document = {
    getElementById(id) { return elements.get(id) || null; },
    createElement(tag) {
      return {
        className: '',
        innerHTML: '',
        querySelector() { return { addEventListener() {} }; }
      };
    }
  };

  const { state } = await import('../static/js/state.js');
  const { renderGitHubStatus, renderGitHubDeviceMatrix } = await import('../static/js/github.js');

  // Connected state
  const connectedData = {
    connected: true,
    user: { login: 'octocat', avatar_url: 'https://github.com/images/error/octocat_happy.gif' },
    token_preview: 'ghp_xxxx',
    synced_devices_count: 3,
    total_devices_count: 5
  };
  renderGitHubStatus(connectedData);
  assert.equal(elements.get('githubUsername').innerText, 'octocat');
  assert.equal(elements.get('githubTokenHint').innerText, 'Token: ghp_xxxx');
  assert.equal(elements.get('githubSyncedCount').innerText, 3);
  assert.equal(elements.get('githubTotalCount').innerText, 5);

  // Disconnected state
  const disconnectedData = { connected: false };
  renderGitHubStatus(disconnectedData);

  // Device matrix
  state.devices = [
    { id: 'dev-1', hostname: 'MacBook', github_sync_enabled: true },
    { id: 'dev-2', hostname: 'LinuxServer', github_sync_enabled: false }
  ];
  renderGitHubDeviceMatrix();
  assert.ok(elements.get('githubDeviceMatrix').children.length >= 2);
});

// ---------------------------------------------------------------------------
// 10. GitHub Device Flow Modal Conflict Rejection Test
// ---------------------------------------------------------------------------

test('startGitHubDeviceFlow rejects flow before making API calls when another modal is open', async () => {
  const toastMsg = { innerText: '' };
  const toast = { classList: { add() {}, remove() {} } };
  const btnGithubLogin = { disabled: false };
  const renameModal = { classList: { add() {}, remove() {} } };

  globalThis.document = {
    body: {
      classList: { add() {}, remove() {} },
      contains() { return false; }
    },
    getElementById(id) {
      if (id === 'toastMsg') return toastMsg;
      if (id === 'toast') return toast;
      if (id === 'btnGithubLogin') return btnGithubLogin;
      if (id === 'renameModal') return renameModal;
      if (id === 'renameDeviceInfo') return { innerText: '' };
      if (id === 'renameDeviceMac') return { innerText: '' };
      if (id === 'deviceAliasInput') return { value: '', focus() {} };
      return null;
    }
  };

  let fetchCalled = false;
  globalThis.fetch = async () => {
    fetchCalled = true;
    throw new Error('fetch should not be called when modal is blocked');
  };

  const { openRenameModal, closeRenameModal } = await import('../static/js/modals.js');
  const { startGitHubDeviceFlow } = await import('../static/js/github.js');

  // Open rename modal first
  openRenameModal('dev-99', 'host-99', 'alias-99', 'mac-99');

  // Attempt to start GitHub Device Flow
  await startGitHubDeviceFlow();

  assert.equal(fetchCalled, false, 'API request must NOT be sent when modal conflict occurs');
  assert.match(toastMsg.innerText, /请先完成或关闭当前操作/);

  // Clean up
  closeRenameModal();
});

// ---------------------------------------------------------------------------
// 11. Escape / closeActiveModal Cleanup & Focus Restoration Test
// ---------------------------------------------------------------------------
