import test from 'node:test';
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { readIndexHTML, readStyleCSS } from './helpers/assets.mjs';

// Helper to load file content
async function loadCSS() {
  return await readStyleCSS();
}

async function loadHTML() {
  return await readIndexHTML();
}

// ---------------------------------------------------------------------------
// 1. Static CSS Breakpoints and Accessibility Rules Tests

test('CSS contains required breakpoints and responsive hierarchy', async () => {
  const css = await loadCSS();

  // Check defined breakpoints
  assert.match(css, /@media\s*\(\s*max-width:\s*1100px\s*\)/, 'CSS must contain 1100px breakpoint');
  assert.match(css, /@media\s*\(\s*max-width:\s*900px\s*\)/, 'CSS must contain 900px breakpoint');
  assert.match(css, /@media\s*\(\s*max-width:\s*640px\s*\)/, 'CSS must contain 640px breakpoint');
  assert.match(css, /@media\s*\(\s*max-width:\s*400px\s*\)/, 'CSS must contain 400px breakpoint');

  // Check prefers-reduced-motion
  assert.match(css, /@media\s*\(\s*prefers-reduced-motion:\s*reduce\s*\)/, 'CSS must support prefers-reduced-motion: reduce');

  // Check safe-area-inset
  assert.match(css, /env\(\s*safe-area-inset-top/i, 'CSS must support safe-area-inset-top');
  assert.match(css, /env\(\s*safe-area-inset-bottom/i, 'CSS must support safe-area-inset-bottom');
  assert.match(css, /env\(\s*safe-area-inset-left/i, 'CSS must support safe-area-inset-left');
  assert.match(css, /env\(\s*safe-area-inset-right/i, 'CSS must support safe-area-inset-right');

  // Check dvh with vh fallback
  assert.match(css, /100dvh/, 'CSS must use 100dvh for dynamic mobile viewport');
  assert.match(css, /100vh/, 'CSS must provide 100vh fallback');

  // Check inputs have font-size >= 16px on mobile to prevent iOS zoom
  assert.match(css, /input.*16px|font-size:\s*16px|\.form-control/i, 'Form inputs must have 16px font-size protection');

  // Check table cardification CSS for mobile
  assert.match(css, /data-table|commands-table|table-responsive/, 'Table styling must exist');
  assert.match(css, /data-label/, 'CSS must support data-label for mobile cardification');

  // Check device card mobile responsive rules
  assert.match(css, /\.device-grid\s*\{[^}]*grid-template-columns:\s*minmax\(0,\s*1fr\)/, 'CSS must enforce minmax(0, 1fr) on mobile device grid');
  assert.match(css, /\.device-card\s*\{[^}]*min-width:\s*0/, 'CSS must enforce min-width: 0 on device-card');
  assert.match(css, /\.device-card-header|\.header-badges/, 'CSS must adapt device card header for mobile');
  assert.match(css, /\.device-actions/, 'CSS must adapt device card actions for mobile');
  assert.match(css, /\.btn-ssh-box/, 'CSS must style SSH box for mobile');

  // Check top header single row and dashboard actions responsive layout
  assert.match(css, /\.top-header\s*\{[^}]*flex-direction:\s*row/, 'CSS must maintain single-row top-header on mobile <= 640px');
  assert.match(css, /\.dashboard-actions-group\s*\{[^}]*grid-template-columns:\s*1fr\s+1fr/, 'CSS must style dashboard actions as 2-column grid on mobile <= 640px');
  assert.match(css, /\.dashboard-actions-group\s*\{[^}]*grid-template-columns:\s*1fr;/, 'CSS must style dashboard actions as single column on mobile <= 400px');

  // Check body scroll lock class
  assert.match(css, /body\.modal-open|body\.sidebar-open|overflow:\s*hidden/, 'Body scroll lock rule must exist');

  // Verify CSS brace balancing to prevent nested selector or unclosed @media traps
  let openBraces = 0;
  for (let i = 0; i < css.length; i++) {
    if (css[i] === '{') openBraces++;
    else if (css[i] === '}') openBraces--;
    assert.ok(openBraces >= 0, `CSS has unexpected closing brace at character ${i}`);
  }
  assert.equal(openBraces, 0, 'CSS must have fully balanced open and closing braces');

  // Verify .login-overlay is defined globally (outside media queries)
  const loginOverlayDef = css.match(/\.login-overlay\s*\{[^}]*position:\s*fixed[^}]*\}/);
  assert.ok(loginOverlayDef, '.login-overlay must define position: fixed globally');
});

// ---------------------------------------------------------------------------
// 2. HTML DOM Compatibility and Semantic Attribute Contracts
// ---------------------------------------------------------------------------

test('HTML preserves all required DOM IDs and structural contracts', async () => {
  const html = await loadHTML();

  const requiredIDs = [
    // Pages
    'pageDashboard', 'pageDevices', 'pageOnboarding', 'pageGithub', 'pageCommands', 'pageSettings',
    // Nav
    'navDashboard', 'navDevices', 'navOnboarding', 'navCommands', 'navSettings', 'navDeviceBadge',
    'settingsTabGithub', 'settingsTabUsers',
    // Sidebar
    'appSidebar', 'sidebarToggleBtn', 'sidebarCloseBtn', 'sidebarBackdrop', 'liveStatusText', 'sidebarTokenStatus',
    // Top Bar
    'currentPageTitle', 'currentPageDesc', 'btnSyncAll', 'btnUpgradeAll', 'refreshBtn', 'btnLogout', 'adminUsernameDisplay',
    // Global Stats
    'statTotalDevices', 'statSyncedDevices', 'statPendingDevices', 'statLatestVersion',
    // Dashboard Page
    'dashboardDeviceCount', 'dashboardDeviceSummary', 'dashboardInstallPreviewCode', 'dashboardCopyBtn',
    'dashboardGithubContent', 'clearLogsBtn', 'eventLogContainer',
    // Devices Page
    'deviceListCount', 'deviceFilterPills', 'deviceSearchInput', 'deviceContainer',
    // Onboarding Page
    'claimTokenCountdown', 'btnRefreshClaimToken', 'installCommandCode', 'copyCommandBtn',
    // GitHub Page
    'githubCardBody', 'githubLoading', 'githubConnected', 'githubDisconnected',
    'githubUsername', 'githubTokenHint', 'githubSyncedCount', 'githubTotalCount',
    'githubAvatar', 'githubAvatarFallback', 'btnGithubLogin', 'btnGithubDisconnect', 'githubDeviceMatrix',
    // Commands Page
    'commandCount', 'commandsTableBody',
    // Settings Page
    'settingsServerUrlInput', 'settingsSaveBtn', 'settingsClearBtn', 'changePasswordForm',
    'oldPasswordInput', 'newPasswordInput', 'confirmPasswordInput', 'savePasswordBtn', 'changePasswordAlert',
    'serverNetworkResolvedInterface', 'serverNetworkResolvedAddress', 'serverNetworkDetectionMessage',
    'serverNetworkRedetectBtn', 'serverIPv6EndpointInput', 'copyServerIPv6EndpointBtn',
    // Modals
    'ipModal', 'ipModalTitle', 'ipModalDesc', 'ipModalList', 'closeIpModalBtn', 'doneIpModalBtn',
    'renameModal', 'renameDeviceInfo', 'renameDeviceMac', 'deviceAliasInput', 'closeRenameModalBtn', 'cancelRenameModalBtn', 'saveRenameBtn',
    'githubDeviceModal', 'githubUserCodeDisplay', 'copyGithubUserCodeBtn', 'githubVerifyLink', 'closeGithubDeviceModalBtn', 'cancelGithubDeviceModalBtn',
    'deviceHealthModal', 'healthModalTitle', 'healthModalSubtitle', 'healthModalStatusBadge',
    'healthModalReasonsList', 'healthModalFactsGrid', 'healthModalEventsTimeline', 'closeHealthModalBtn', 'closeHealthModalBtnFooter',
    // Login & Toast
    'loginOverlay', 'loginForm', 'loginUsername', 'loginPassword', 'loginRememberMe', 'loginSubmitBtn', 'loginError',
    'toast', 'toastMsg'
  ];

  for (const id of requiredIDs) {
    const pattern = new RegExp(`id="${id}"`);
    assert.ok(pattern.test(html), `index.html must retain id="${id}"`);
  }

  assert.doesNotMatch(html, /id="serverNetworkInterfaceInput"/, 'server network interface must not be user-editable');
  assert.doesNotMatch(html, /id="serverNetworkRecordsInput"/, 'server network records input must be removed');
  assert.doesNotMatch(html, /id="serverNetworkExternalWriterConfirmed"/, 'server network external writer checkbox must be removed');
  assert.doesNotMatch(html, /id="serverNetworkSaveBtn"/, 'server network save button must be removed');

  // Verify health facts grid does not have inline grid-template-columns
  assert.doesNotMatch(html, /style="[^"]*grid-template-columns:\s*1fr\s+1fr/i, 'Inline grid-template-columns must be migrated to CSS class');

  // Verify sidebar toggle button has accessibility attributes
  assert.match(html, /id="sidebarToggleBtn"[^>]*aria-label|aria-expanded/i, 'sidebarToggleBtn should have accessibility attributes');

  // Verify currentPageTitle has tabindex="-1" for programmatic focus
  assert.match(html, /id="currentPageTitle"[^>]*tabindex="-1"/i, 'currentPageTitle must declare tabindex="-1" for programmatic focus');

  // Verify dashboard batch actions panel exists and contains batch buttons
  assert.match(html, /class="[^"]*dashboard-actions-panel[^"]*"[^>]*>[\s\S]*?id="btnSyncAll"[\s\S]*?id="btnUpgradeAll"/, 'index.html must contain dashboard-actions-panel enclosing btnSyncAll and btnUpgradeAll');
});

// ---------------------------------------------------------------------------
// 3. Operation History (Commands) Table DOM Cardification Test
// ---------------------------------------------------------------------------

test('fetchCommands populates data-label on each td for mobile responsive card presentation', async () => {
  const tableBody = {
    innerHTML: '',
    children: []
  };
  const countSpan = { textContent: '' };

  globalThis.window = { location: { origin: 'http://homeagent.test' } };
  globalThis.localStorage = { getItem() { return null; } };
  globalThis.document = {
    getElementById(id) {
      if (id === 'commandsTableBody') return tableBody;
      if (id === 'commandCount') return countSpan;
      return null;
    }
  };

  const sampleCommandsResponse = {
    commands: [
      {
        id: 'cmd-001',
        device_id: 'macbook-pro-8-local-0e93c101',
        kind: 'ssh_keys',
        status: 'succeeded',
        created_at: '2026-08-25T04:00:00Z',
        error_message: ''
      },
      {
        id: 'cmd-002',
        device_id: 'debian-server-fa8102',
        kind: 'upgrade',
        status: 'failed',
        created_at: '2026-08-25T04:05:00Z',
        error_message: 'network timeout connecting to mirror'
      }
    ]
  };

  globalThis.fetch = async (url) => {
    assert.match(url, /\/api\/v1\/commands/);
    return new Response(JSON.stringify(sampleCommandsResponse), {
      status: 200,
      headers: { 'Content-Type': 'application/json' }
    });
  };

  const { fetchCommands } = await import('../static/js/commands.js');
  await fetchCommands();

  assert.equal(countSpan.textContent, '2 条');
  assert.match(tableBody.innerHTML, /data-label="时间"/);
  assert.match(tableBody.innerHTML, /data-label="设备"/);
  assert.match(tableBody.innerHTML, /data-label="类型"/);
  assert.match(tableBody.innerHTML, /data-label="状态"/);
  assert.match(tableBody.innerHTML, /data-label="结果"/);
  assert.match(tableBody.innerHTML, /SSH 密钥同步/);
  assert.match(tableBody.innerHTML, /network timeout/);
});

// ---------------------------------------------------------------------------
// 4. Modal Manager Singleton Conflict Rejection & Scroll Lock Tests
// ---------------------------------------------------------------------------

test('modal manager enforces single active modal and controls scroll lock', async () => {
  const bodyClasses = new Set();
  const elementMap = new Map();

  function makeEl(id) {
    const classes = new Set(['hidden']);
    const el = {
      id,
      innerText: '',
      innerHTML: '',
      value: '',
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
    elementMap.set(id, el);
    return el;
  }

  ['ipModal', 'renameModal', 'githubDeviceModal', 'deviceHealthModal', 'toast', 'toastMsg',
   'renameDeviceInfo', 'renameDeviceMac', 'deviceAliasInput', 'ipModalTitle', 'ipModalDesc', 'ipModalList',
   'healthModalTitle', 'healthModalSubtitle', 'healthModalStatusBadge', 'healthModalReasonsList',
   'healthModalFactsGrid', 'healthModalEventsTimeline'].forEach(id => makeEl(id));

  globalThis.window = { location: { origin: 'http://homeagent.test' } };
  globalThis.localStorage = { getItem() { return null; } };
  globalThis.document = {
    body: {
      classList: {
        add(...names) { names.forEach(n => bodyClasses.add(n)); },
        remove(...names) { names.forEach(n => bodyClasses.delete(n)); },
        contains(n) { return bodyClasses.has(n); }
      }
    },
    getElementById(id) {
      return elementMap.get(id) || null;
    },
    createElement() {
      return makeEl('temp');
    },
    querySelectorAll() {
      return [];
    }
  };

  const { openRenameModal, closeRenameModal, openIpModal, closeIpModal, isAnyModalOpen } = await import('../static/js/modals.js');

  // Initially no modal is open
  assert.equal(isAnyModalOpen(), false);
  assert.equal(bodyClasses.has('modal-open'), false);

  // Open rename modal
  openRenameModal('dev-1', 'host-1', 'alias-1', 'mac-1');
  assert.equal(isAnyModalOpen(), true);
  assert.equal(elementMap.get('renameModal').classList.contains('hidden'), false);
  assert.equal(bodyClasses.has('modal-open'), true);

  // Attempting to open IP modal while rename modal is open should be rejected
  elementMap.get('toastMsg').innerText = '';
  openIpModal('host-1', 'IPv4', ['192.168.1.1']);

  // IP modal must remain hidden because rename modal is already active
  assert.equal(elementMap.get('ipModal').classList.contains('hidden'), true);
  assert.equal(elementMap.get('renameModal').classList.contains('hidden'), false);

  // Close rename modal
  closeRenameModal();
  assert.equal(isAnyModalOpen(), false);
  assert.equal(elementMap.get('renameModal').classList.contains('hidden'), true);
  assert.equal(bodyClasses.has('modal-open'), false);

  // Now IP modal can be opened
  openIpModal('host-1', 'IPv4', ['192.168.1.1']);
  assert.equal(isAnyModalOpen(), true);
  assert.equal(elementMap.get('ipModal').classList.contains('hidden'), false);
  assert.equal(bodyClasses.has('modal-open'), true);

  // Clean up
  closeIpModal();
  assert.equal(isAnyModalOpen(), false);
});

// ---------------------------------------------------------------------------
// 5. Sidebar Drawer State & Scroll Lock Tests
// ---------------------------------------------------------------------------

test('mobile sidebar toggle updates aria-expanded and locks body scroll', async () => {
  const bodyClasses = new Set();
  const sidebarClasses = new Set();
  const backdropClasses = new Set(['hidden']);
  let toggleAriaExpanded = 'false';

  const appSidebar = {
    classList: {
      add(...names) { names.forEach(n => sidebarClasses.add(n)); },
      remove(...names) { names.forEach(n => sidebarClasses.delete(n)); },
      contains(n) { return sidebarClasses.has(n); }
    }
  };
  const sidebarBackdrop = {
    classList: {
      add(...names) { names.forEach(n => backdropClasses.add(n)); },
      remove(...names) { names.forEach(n => backdropClasses.delete(n)); },
      contains(n) { return backdropClasses.has(n); }
    }
  };
  const sidebarToggleBtn = {
    setAttribute(name, val) {
      if (name === 'aria-expanded') toggleAriaExpanded = String(val);
    },
    getAttribute(name) {
      if (name === 'aria-expanded') return toggleAriaExpanded;
      return null;
    }
  };

  globalThis.window = { location: { origin: 'http://homeagent.test', hash: '' }, addEventListener() {} };
  globalThis.localStorage = { getItem() { return null; } };
  globalThis.document = {
    body: {
      classList: {
        add(...names) { names.forEach(n => bodyClasses.add(n)); },
        remove(...names) { names.forEach(n => bodyClasses.delete(n)); },
        contains(n) { return bodyClasses.has(n); }
      }
    },
    getElementById(id) {
      if (id === 'appSidebar') return appSidebar;
      if (id === 'sidebarBackdrop') return sidebarBackdrop;
      if (id === 'sidebarToggleBtn') return sidebarToggleBtn;
      return null;
    },
    querySelectorAll() {
      return [];
    }
  };

  const { openMobileSidebar, closeMobileSidebar } = await import('../static/js/router.js');

  // Open sidebar
  openMobileSidebar();
  assert.equal(sidebarClasses.has('open'), true);
  assert.equal(backdropClasses.has('hidden'), false);
  assert.equal(bodyClasses.has('sidebar-open'), true);
  assert.equal(toggleAriaExpanded, 'true');

  // Close sidebar
  closeMobileSidebar();
  assert.equal(sidebarClasses.has('open'), false);
  assert.equal(backdropClasses.has('hidden'), true);
  assert.equal(bodyClasses.has('sidebar-open'), false);
  assert.equal(toggleAriaExpanded, 'false');
});

// ---------------------------------------------------------------------------
// 6. Onboarding Command Generation & Expired State Tests
// ---------------------------------------------------------------------------
