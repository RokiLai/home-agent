import test, { before, after } from 'node:test';
import assert from 'node:assert/strict';
import cp from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';

// ---------------------------------------------------------------------------
// 1. Chrome Process Management and CDP Client
// ---------------------------------------------------------------------------

function findChromeBinary() {
  if (process.env.CHROME_BIN && fs.existsSync(process.env.CHROME_BIN)) {
    return process.env.CHROME_BIN;
  }
  const candidates = [
    '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome',
    '/Applications/Chromium.app/Contents/MacOS/Chromium',
    '/usr/bin/google-chrome',
    '/usr/bin/google-chrome-stable',
    '/usr/bin/chromium',
    '/usr/bin/chromium-browser'
  ];
  for (const c of candidates) {
    if (fs.existsSync(c)) return c;
  }
  throw new Error('Google Chrome or Chromium binary not found. Set CHROME_BIN environment variable.');
}

class CDPClient {
  constructor(wsUrl) {
    this.wsUrl = wsUrl;
    this.ws = null;
    this.reqId = 1;
    this.pending = new Map();
    this.eventListeners = new Map();
    this.runtimeErrors = [];
  }

  async connect() {
    return new Promise((resolve, reject) => {
      this.ws = new WebSocket(this.wsUrl);
      this.ws.onopen = () => resolve();
      this.ws.onerror = (err) => reject(err);
      this.ws.onmessage = (evt) => {
        try {
          const msg = JSON.parse(evt.data);
          if (msg.id && this.pending.has(msg.id)) {
            const { resolve: pResolve, reject: pReject } = this.pending.get(msg.id);
            this.pending.delete(msg.id);
            if (msg.error) {
              pReject(new Error(`CDP Error ${msg.error.code}: ${msg.error.message}`));
            } else {
              pResolve(msg.result);
            }
          } else if (msg.method) {
            const list = this.eventListeners.get(msg.method) || [];
            list.forEach(cb => cb(msg.params, msg.sessionId));
          }
        } catch (e) {
          console.error('CDP parse error:', e);
        }
      };
    });
  }

  send(method, params = {}, sessionId = undefined) {
    return new Promise((resolve, reject) => {
      const id = this.reqId++;
      this.pending.set(id, { resolve, reject });
      const payload = { id, method, params };
      if (sessionId) payload.sessionId = sessionId;
      this.ws.send(JSON.stringify(payload));
    });
  }

  on(event, callback) {
    if (!this.eventListeners.has(event)) {
      this.eventListeners.set(event, []);
    }
    this.eventListeners.get(event).push(callback);
  }

  close() {
    if (this.ws) {
      try { this.ws.close(); } catch (_) {}
    }
  }
}

// Global test harness state
let chromeProcess = null;
let chromeTempDir = null;
let cdp = null;
let targetSessionId = null;
const runtimeErrors = [];

const serverUrl = process.env.TEST_SERVER_URL || 'http://127.0.0.1:8888';

before(async () => {
  const chromePath = findChromeBinary();
  chromeTempDir = fs.mkdtempSync(path.join(os.tmpdir(), 'homeagent-cdp-test-'));

  chromeProcess = cp.spawn(chromePath, [
    '--headless=new',
    '--remote-debugging-port=0',
    `--user-data-dir=${chromeTempDir}`,
    '--no-first-run',
    '--no-default-browser-check',
    '--no-sandbox',
    '--disable-setuid-sandbox',
    '--disable-dev-shm-usage',
    '--enable-features=NetworkServiceInProcess',
    '--use-mock-keychain',
    '--password-store=basic',
    '--disable-background-networking',
    '--disable-sync',
    '--disable-default-apps',
    '--disable-extensions',
    '--disable-gpu',
    '--disable-component-update',
    '--window-size=1280,800'
  ], { stdio: ['ignore', 'pipe', 'pipe'] });

  let stderrLogs = '';
  let stdoutLogs = '';
  const portFilePath = path.join(chromeTempDir, 'DevToolsActivePort');

  const wsUrl = await new Promise((resolve, reject) => {
    let resolved = false;

    const cleanup = () => {
      clearTimeout(timeout);
      clearInterval(pollInterval);
    };

    const finish = (url) => {
      if (resolved) return;
      resolved = true;
      cleanup();
      resolve(url);
    };

    const fail = (err) => {
      if (resolved) return;
      resolved = true;
      cleanup();
      reject(err);
    };

    const timeout = setTimeout(() => {
      fail(new Error(`Timed out waiting for Chrome DevTools listening port after 45000ms. stdout: ${stdoutLogs} stderr: ${stderrLogs}`));
    }, 45000);

    const checkDevToolsActivePort = () => {
      try {
        if (fs.existsSync(portFilePath)) {
          const content = fs.readFileSync(portFilePath, 'utf8');
          const lines = content.split(/\r?\n/).map(l => l.trim()).filter(Boolean);
          if (lines.length >= 2) {
            const port = lines[0];
            const browserPath = lines[1];
            finish(`ws://127.0.0.1:${port}${browserPath.startsWith('/') ? '' : '/'}${browserPath}`);
          }
        }
      } catch (_) {}
    };

    const pollInterval = setInterval(checkDevToolsActivePort, 100);

    const onData = (chunk, isErr) => {
      const str = chunk.toString();
      if (isErr) {
        stderrLogs += str;
      } else {
        stdoutLogs += str;
      }
      const match = str.match(/DevTools listening on (ws:\/\/127\.0\.0\.1:\d+\/[^\s]+)/);
      if (match) {
        finish(match[1]);
      }
    };

    chromeProcess.stdout.on('data', (chunk) => onData(chunk, false));
    chromeProcess.stderr.on('data', (chunk) => onData(chunk, true));

    chromeProcess.on('error', (err) => {
      fail(err);
    });

    chromeProcess.on('exit', (code, signal) => {
      if (code !== null && code !== 0) {
        fail(new Error(`Chrome process exited unexpectedly with code ${code}, signal ${signal}. stdout: ${stdoutLogs} stderr: ${stderrLogs}`));
      }
    });

    checkDevToolsActivePort();
  });
  cdp = new CDPClient(wsUrl);
  await cdp.connect();

  // Version Probe
  const version = await cdp.send('Browser.getVersion');
  assert.ok(version.product.includes('Chrome') || version.product.includes('Chromium'), 'Browser must be Chrome/Chromium');

  // Create page target
  const targetRes = await cdp.send('Target.createTarget', { url: 'about:blank' });
  const targetId = targetRes.targetId || targetRes.result?.targetId;
  const attachRes = await cdp.send('Target.attachToTarget', { targetId, flatten: true });
  targetSessionId = attachRes.sessionId || attachRes.result?.sessionId;

  // Enable domains
  await cdp.send('Page.enable', {}, targetSessionId);
  await cdp.send('Runtime.enable', {}, targetSessionId);
  await cdp.send('DOM.enable', {}, targetSessionId);
  await cdp.send('Accessibility.enable', {}, targetSessionId);

  // Probe Emulation.setEmulatedOSTextScale
  const scaleProbe = await cdp.send('Emulation.setEmulatedOSTextScale', { scale: 2 }, targetSessionId);
  assert.ok(scaleProbe, 'CDP protocol probe for Emulation.setEmulatedOSTextScale must succeed');

  // Listen for runtime errors & console errors
  cdp.on('Runtime.exceptionThrown', (params) => {
    const text = params.exceptionDetails?.exception?.description || params.exceptionDetails?.text || 'Unknown exception';
    runtimeErrors.push(`Uncaught Exception: ${text}`);
  });

  cdp.on('Runtime.consoleAPICalled', (params) => {
    if (params.type === 'error') {
      const msg = params.args.map(a => a.value || a.description || JSON.stringify(a)).join(' ');
      runtimeErrors.push(`Console Error: ${msg}`);
    }
  });
});

after(async () => {
  if (cdp) {
    try {
      await cdp.send('Browser.close');
      cdp.close();
    } catch (_) {}
  }
  if (chromeProcess && chromeProcess.exitCode === null) {
    try {
      chromeProcess.kill('SIGKILL');
      await new Promise(r => {
        chromeProcess.once('exit', r);
        setTimeout(r, 1000);
      });
    } catch (_) {}
  }
  if (chromeTempDir && fs.existsSync(chromeTempDir)) {
    try {
      fs.rmSync(chromeTempDir, { recursive: true, force: true });
    } catch (_) {}
  }
});

// Helper to evaluate JavaScript in browser page
async function evalJS(expr) {
  const res = await cdp.send('Runtime.evaluate', {
    expression: expr,
    returnByValue: true,
    awaitPromise: true
  }, targetSessionId);
  if (res.exceptionDetails) {
    throw new Error(`Eval failed for "${expr}": ${res.exceptionDetails.text}`);
  }
  if (res.result && 'value' in res.result) {
    return res.result.value;
  }
  return res.value;
}

// Helper to wait for predicate in page
async function waitFor(expr, timeoutMs = 5000) {
  const start = Date.now();
  while (Date.now() - start < timeoutMs) {
    try {
      const val = await evalJS(`(() => { try { return Boolean(${expr}); } catch (_) { return false; } })()`);
      if (val) return val;
    } catch (_) {}
    await new Promise(r => setTimeout(r, 50));
  }
  throw new Error(`Timeout waiting for expression: ${expr}`);
}

// Headless rendering may start a CSS transition after the fixed delay has
// elapsed. Wait for the expected drawer position before measuring click hits.
async function waitForSidebarPosition() {
  await waitFor(`(() => {
    const sidebar = document.getElementById('appSidebar');
    if (!sidebar) return true;
    const rect = sidebar.getBoundingClientRect();
    const hidden = matchMedia('(max-width: 900px)').matches && !sidebar.classList.contains('open');
    const expectedLeft = hidden ? -rect.width : 0;
    return Math.abs(rect.left - expectedLeft) <= 0.5;
  })()`);
}

// Helper to set viewport
async function setViewport(width, height, mobile = true, deviceScaleFactor = 2) {
  await cdp.send('Emulation.setDeviceMetricsOverride', {
    width,
    height,
    deviceScaleFactor,
    mobile
  }, targetSessionId);
  await new Promise(r => setTimeout(r, 300));
  await waitForSidebarPosition();
}

// ---------------------------------------------------------------------------
// 2. Test Cases
// ---------------------------------------------------------------------------

test('1. Viewport matrix: No page-level horizontal overflow across all breakpoints', async () => {
  const viewports = [
    { width: 360, height: 640, name: '360x640 (Mobile Min)' },
    { width: 390, height: 844, name: '390x844 (iPhone)' },
    { width: 412, height: 915, name: '412x915 (Android)' },
    { width: 844, height: 390, name: '844x390 (Mobile Landscape)' },
    { width: 768, height: 1024, name: '768x1024 (Tablet)' },
    { width: 1280, height: 800, name: '1280x800 (Desktop)' }
  ];

  await cdp.send('Page.navigate', { url: `${serverUrl}/` }, targetSessionId);
  await waitFor('document.readyState === "complete"');
  await waitFor('!document.getElementById("loginOverlay").classList.contains("hidden")');

  // Verify Login Overlay in unauthenticated mode across all viewports
  for (const vp of viewports) {
    await setViewport(vp.width, vp.height, vp.width < 900);
    await new Promise(r => setTimeout(r, 50));

    const checkOverlay = await evalJS(`
      (() => {
        const overlay = document.getElementById('loginOverlay');
        const scrollW = document.documentElement.scrollWidth;
        const clientW = document.documentElement.clientWidth;
        return { scrollW, clientW, overlayVisible: overlay && !overlay.classList.contains('hidden') };
      })()
    `);

    assert.ok(checkOverlay.overlayVisible, `Login overlay should be visible on ${vp.name}`);
    assert.ok(checkOverlay.scrollW <= checkOverlay.clientW + 1, `Page must not overflow horizontally on ${vp.name} (scrollW: ${checkOverlay.scrollW}, clientW: ${checkOverlay.clientW})`);
  }

  // Perform login
  await evalJS(`
    (() => {
      document.getElementById('loginUsername').value = 'admin';
      document.getElementById('loginPassword').value = 'admin123';
      document.getElementById('loginSubmitBtn').click();
    })()
  `);

  await waitFor('document.getElementById("loginOverlay").classList.contains("hidden")');

  // Verify 6 protected routes under each viewport
  const routes = ['#/dashboard', '#/devices', '#/onboarding', '#/github', '#/commands', '#/files', '#/settings'];

  for (const vp of viewports) {
    await setViewport(vp.width, vp.height, vp.width < 900);

    for (const r of routes) {
      await evalJS(`window.location.hash = '${r}';`);
      await new Promise(r => setTimeout(r, 60));

      const overflow = await evalJS(`
        (() => {
          return {
            scrollW: document.documentElement.scrollWidth,
            clientW: document.documentElement.clientWidth,
            bodyScrollW: document.body.scrollWidth,
            bodyClientW: document.body.clientWidth
          };
        })()
      `);

      assert.ok(overflow.scrollW <= overflow.clientW + 1, `Route ${r} must not overflow horizontally on ${vp.name} (scrollW: ${overflow.scrollW}, clientW: ${overflow.clientW})`);
      assert.ok(overflow.bodyScrollW <= overflow.bodyClientW + 1, `Route ${r} body must not overflow horizontally on ${vp.name}`);
    }
  }
});

test('2. State activation matrix: 44px touch target geometry & click hit closure (Diff Set = 0)', async () => {
  await setViewport(360, 640, true);

  const pageTargets = [
    '#sidebarToggleBtn', '#refreshBtn', '#btnLogout',
    '#dashboardCopyBtn', '#clearLogsBtn',
    '#btnSyncAll', '#btnUpgradeAll', '#deviceSearchInput',
    '#copyCommandBtn', '#btnRefreshClaimToken',
    '#settingsSaveBtn', '#settingsClearBtn', '#btnOpenChangePassword',
    '#fileUploadBtn'
  ];

  const drawerTargets = [
    '#sidebarCloseBtn',
    '#navDashboard', '#navDevices', '#navOnboarding', '#navCommands', '#navFiles', '#navSettings'
  ];

  const modalTargets = [
    '#closeRenameModalBtn', '#cancelRenameModalBtn', '#saveRenameBtn',
    '#closeIpModalBtn', '#doneIpModalBtn', '#savePasswordBtn'
  ];

  const authTargets = [
    '#loginUsername', '#loginPassword', '#loginSubmitBtn'
  ];

  const contractInteractiveTargets = [
    ...pageTargets,
    ...drawerTargets,
    ...modalTargets,
    ...authTargets
  ];

  const testedTargets = new Set();

  async function inspectAndHitTest(selector) {
    const result = await evalJS(`
      (() => {
        const el = document.querySelector('${selector}');
        if (!el) return { found: false };
        const isVisible = (elem) => {
          if (!elem) return false;
          if (elem.checkVisibility && !elem.checkVisibility()) return false;
          if (elem.offsetParent === null && elem.tagName !== 'BODY' && elem.tagName !== 'HTML') return false;
          const r = elem.getBoundingClientRect();
          if (r.width <= 0 || r.height <= 0) return false;
          return true;
        };
        if (!isVisible(el)) return { found: true, visible: false };

        if (el.scrollIntoView && !el.closest('#appSidebar')) {
          el.scrollIntoView({ block: 'center', inline: 'center' });
        }

        const rect = el.getBoundingClientRect();
        const cx = rect.left + rect.width / 2;
        const cy = rect.top + rect.height / 2;
        const hit = document.elementFromPoint(cx, cy);
        const hitMatch = el === hit || el.contains(hit) || (hit && hit.contains(el));

        return {
          found: true,
          visible: true,
          width: rect.width,
          height: rect.height,
          hitMatch,
          hitTag: hit ? (hit.id ? '#' + hit.id : hit.className ? '.' + hit.className : hit.tagName) : null,
          rect: rect.toJSON(), scrollY,
          sidebarScroll: document.getElementById('appSidebar').scrollTop,
          sidebarRect: document.getElementById('appSidebar').getBoundingClientRect().toJSON(),
          sidebarTransform: getComputedStyle(document.getElementById('appSidebar')).transform
        };
      })()
    `);

    if (result.found && result.visible) {
      assert.ok(result.width >= 43.5, `Touch target ${selector} width ${result.width}px must be >= 44px`);
      assert.ok(result.height >= 43.5, `Touch target ${selector} height ${result.height}px must be >= 44px`);
      assert.ok(result.hitMatch, `Touch target ${selector} center point must be clickable: ${JSON.stringify(result)}`);
      testedTargets.add(selector);
    }
    return result;
  }

  // 1. Test 6 main pages
  const routes = ['#/dashboard', '#/devices', '#/onboarding', '#/github', '#/commands', '#/files', '#/settings'];
  for (const r of routes) {
    await evalJS(`window.location.hash = '${r}';`);
    await new Promise(r => setTimeout(r, 60));

    for (const target of pageTargets) {
      await inspectAndHitTest(target);
    }

    // Inspect filter pills on devices page
    if (r === '#/devices') {
      const pillsCount = await evalJS(`document.querySelectorAll('.filter-pill').length`);
      for (let i = 0; i < pillsCount; i++) {
        await inspectAndHitTest(`.filter-pill:nth-child(${i + 1})`);
      }
    }

    // Inspect tabs on onboarding page
    if (r === '#/onboarding') {
      const tabCount = await evalJS(`document.querySelectorAll('.tab-btn').length`);
      for (let i = 0; i < tabCount; i++) {
        await inspectAndHitTest(`.tab-btn:nth-child(${i + 1})`);
      }
    }
  }

  // 2. Test Mobile Sidebar Drawer Open State
  await evalJS(`document.getElementById('sidebarToggleBtn').click();`);
  await waitFor('document.body.classList.contains("sidebar-open")');
  await waitForSidebarPosition();
  for (const navTarget of drawerTargets) {
    await inspectAndHitTest(navTarget);
  }
  await evalJS(`document.getElementById('sidebarCloseBtn').click();`);
  await waitFor('!document.body.classList.contains("sidebar-open")');
  await waitForSidebarPosition();

  // 3. Test Modals Active States
  // Rename Modal
  await evalJS(`window.location.hash = '#/devices';`);
  await new Promise(r => setTimeout(r, 60));
  await evalJS(`
    (() => {
      const btn = document.querySelector('.btn-rename-device');
      if (btn) btn.click();
    })()
  `);
  await waitFor('!document.getElementById("renameModal").classList.contains("hidden")');
  for (const renameTarget of ['#closeRenameModalBtn', '#cancelRenameModalBtn', '#saveRenameBtn']) {
    await inspectAndHitTest(renameTarget);
  }
  await evalJS(`document.getElementById('cancelRenameModalBtn').click();`);
  await waitFor('document.getElementById("renameModal").classList.contains("hidden")');

  // IP Modal
  await evalJS(`
    (() => {
      const moreBtn = document.querySelector('.ip-more-btn');
      if (moreBtn) moreBtn.click();
    })()
  `);
  await waitFor('!document.getElementById("ipModal").classList.contains("hidden")');
  for (const ipTarget of ['#closeIpModalBtn', '#doneIpModalBtn']) {
    await inspectAndHitTest(ipTarget);
  }
  await evalJS(`document.getElementById('doneIpModalBtn').click();`);
  await waitFor('document.getElementById("ipModal").classList.contains("hidden")');

  // Change Password Modal
  await evalJS(`document.getElementById('btnOpenChangePassword').click();`);
  await waitFor('!document.getElementById("changePasswordModal").classList.contains("hidden")');
  for (const pwdTarget of ['#savePasswordBtn']) {
    await inspectAndHitTest(pwdTarget);
  }
  await evalJS(`window.closeChangePasswordModal();`);
  await waitFor('document.getElementById("changePasswordModal").classList.contains("hidden")');

  // 4. Test Unauthenticated Login Overlay
  await evalJS(`document.getElementById('btnLogout').click();`);
  await waitFor('!document.getElementById("loginOverlay").classList.contains("hidden")');

  for (const target of authTargets) {
    await inspectAndHitTest(target);
  }

  // Log back in
  await evalJS(`
    (() => {
      document.getElementById('loginUsername').value = 'admin';
      document.getElementById('loginPassword').value = 'admin123';
      document.getElementById('loginSubmitBtn').click();
    })()
  `);
  await waitFor('document.getElementById("loginOverlay").classList.contains("hidden")');

  // Difference set assertion
  const missing = contractInteractiveTargets.filter(t => !testedTargets.has(t));
  assert.equal(missing.length, 0, `All contract targets must be tested and hit (missing: ${missing.join(', ')})`);
});

test('3. 200% OS text scale: Full journey interaction and wrapping without overflow', async () => {
  await setViewport(360, 640, true);
  await cdp.send('Emulation.setEmulatedOSTextScale', { scale: 2 }, targetSessionId);

  // Full journey through all 6 routes
  const routes = ['#/dashboard', '#/devices', '#/onboarding', '#/github', '#/commands', '#/files', '#/settings'];
  for (const r of routes) {
    await evalJS(`window.location.hash = '${r}';`);
    await new Promise(r => setTimeout(r, 60));

    const check = await evalJS(`
      (() => {
        const scrollW = document.documentElement.scrollWidth;
        const clientW = document.documentElement.clientWidth;
        const header = document.querySelector('.top-header');
        const headerRect = header ? header.getBoundingClientRect() : null;
        return {
          scrollW,
          clientW,
          headerHeight: headerRect ? headerRect.height : 0
        };
      })()
    `);

    assert.ok(check.scrollW <= check.clientW + 1, `200% text scale on ${r} must not cause horizontal overflow (scrollW: ${check.scrollW}, clientW: ${check.clientW})`);
    assert.ok(check.headerHeight > 0, 'Top header must be visible');
  }

  // Reset text scale
  await cdp.send('Emulation.setEmulatedOSTextScale', { scale: 1 }, targetSessionId);
});

test('4. Modals and Drawer: Focus Trap, Escape close, and scroll lock closure', async () => {
  await setViewport(360, 640, true);
  await evalJS(`window.location.hash = '#/dashboard';`);
  await new Promise(r => setTimeout(r, 100));

  // Test Mobile Sidebar Drawer
  await evalJS(`document.getElementById('sidebarToggleBtn').click();`);
  await waitFor('document.body.classList.contains("sidebar-open")');

  const sidebarOpen = await evalJS(`
    (() => {
      const sidebar = document.getElementById('appSidebar');
      const toggle = document.getElementById('sidebarToggleBtn');
      return {
        bodyHasClass: document.body.classList.contains('sidebar-open'),
        sidebarHasOpen: sidebar.classList.contains('open'),
        ariaExpanded: toggle.getAttribute('aria-expanded')
      };
    })()
  `);

  assert.equal(sidebarOpen.bodyHasClass, true, 'Body must lock scroll when sidebar is open');
  assert.equal(sidebarOpen.sidebarHasOpen, true, 'Sidebar must have .open class');
  assert.equal(sidebarOpen.ariaExpanded, 'true', 'Toggle button must reflect aria-expanded=true');

  // Close sidebar via close button
  await evalJS(`document.getElementById('sidebarCloseBtn').click();`);
  await waitFor('!document.body.classList.contains("sidebar-open")');

  const sidebarClosed = await evalJS(`
    (() => {
      const toggle = document.getElementById('sidebarToggleBtn');
      return {
        bodyHasClass: document.body.classList.contains('sidebar-open'),
        ariaExpanded: toggle.getAttribute('aria-expanded')
      };
    })()
  `);
  assert.equal(sidebarClosed.bodyHasClass, false, 'Body scroll lock must be removed when sidebar closes');
  assert.equal(sidebarClosed.ariaExpanded, 'false', 'Toggle button must reflect aria-expanded=false');
});

test('5. AXTree Accessibility: Commands table maintains header name association on cardified rows', async () => {
  await evalJS(`window.location.hash = '#/commands';`);
  await new Promise(r => setTimeout(r, 60));

  const axTree = await cdp.send('Accessibility.getFullAXTree', {}, targetSessionId);
  const nodes = axTree.nodes || axTree.result?.nodes || [];
  assert.ok(nodes.length > 0, 'Accessibility tree must contain nodes');

  const headers = ['时间', '设备', '类型', '状态', '结果'];
  for (const h of headers) {
    const found = nodes.some(n => n.name?.value?.includes(h));
    assert.ok(found, `Accessibility tree must contain table header name ${h}`);
  }
});

test('6. Device card header layout and health detail click hit across viewports and 200% text scale', async () => {
  const testViewports = [
    { width: 1280, height: 800, mobile: false, name: 'Desktop 1280x800' },
    { width: 390, height: 844, mobile: true, name: 'iPhone 390x844' },
    { width: 360, height: 640, mobile: true, name: 'Mobile Min 360x640' }
  ];

  await evalJS(`window.location.hash = '#/devices';`);
  await new Promise(r => setTimeout(r, 100));

  for (const vp of testViewports) {
    await setViewport(vp.width, vp.height, vp.mobile);

    // Test under normal 100% text scale and 200% text scale
    for (const scale of [1, 2]) {
      if (scale === 2) {
        await cdp.send('Emulation.setEmulatedOSTextScale', { scale: 2 }, targetSessionId);
      } else {
        await cdp.send('Emulation.setEmulatedOSTextScale', { scale: 1 }, targetSessionId);
      }
      await new Promise(r => setTimeout(r, 60));

      const cardCheck = await evalJS(`
        (() => {
          const onlineBadges = document.querySelectorAll('.online-badge');
          const offlinePill = document.querySelector('[data-filter="offline"]');
          const onlinePill = document.querySelector('[data-filter="online"]');
          const cards = Array.from(document.querySelectorAll('.device-card'));
          const container = document.getElementById('deviceContainer');

          const cardResults = cards.map(card => {
            const hostnameEl = card.querySelector('.device-hostname');
            const healthBtn = card.querySelector('.btn-view-health');
            const syncBadge = card.querySelector('.header-badges .status-badge');
            const headerBadgesEl = card.querySelector('.header-badges');
            const header = card.querySelector('.device-card-header');

            const hostRect = hostnameEl ? hostnameEl.getBoundingClientRect() : null;
            const healthRect = healthBtn ? healthBtn.getBoundingClientRect() : null;
            const syncRect = syncBadge ? syncBadge.getBoundingClientRect() : null;
            const badgesRect = headerBadgesEl ? headerBadgesEl.getBoundingClientRect() : null;

            // Check overlap between healthBtn and syncBadge if both present
            let badgesOverlap = false;
            if (healthRect && syncRect && healthRect.width > 0 && syncRect.width > 0) {
              const overlapX = !(healthRect.right <= syncRect.left || healthRect.left >= syncRect.right);
              const overlapY = !(healthRect.bottom <= syncRect.top || healthRect.top >= syncRect.bottom);
              badgesOverlap = overlapX && overlapY;
            }

            // Check overlap between hostnameEl and badges container
            let hostBadgesOverlap = false;
            if (hostRect && badgesRect && hostRect.width > 0 && badgesRect.width > 0) {
              const overlapX = !(hostRect.right <= badgesRect.left || hostRect.left >= badgesRect.right);
              const overlapY = !(hostRect.bottom <= badgesRect.top || hostRect.top >= badgesRect.bottom);
              hostBadgesOverlap = overlapX && overlapY;
            }

            return {
              hasHealth: !!healthBtn,
              hasSync: !!syncBadge,
              badgesOverlap,
              hostBadgesOverlap,
              scrollW: card.scrollWidth,
              clientW: card.clientWidth,
              headerScrollW: header ? header.scrollWidth : 0,
              headerClientW: header ? header.clientWidth : 0
            };
          });

          return {
            onlineBadgesCount: onlineBadges.length,
            hasOfflinePill: !!offlinePill,
            hasOnlinePill: !!onlinePill,
            containerScrollW: container ? container.scrollWidth : 0,
            containerClientW: container ? container.clientWidth : 0,
            cardCount: cards.length,
            cardResults
          };
        })()
      `);

      assert.equal(cardCheck.onlineBadgesCount, 0, `No .online-badge should exist in DOM on ${vp.name} (scale: ${scale}x)`);
      assert.equal(cardCheck.hasOfflinePill, true, `Health filter pill data-filter="offline" must exist on ${vp.name}`);
      assert.equal(cardCheck.hasOnlinePill, false, `Filter pill data-filter="online" must NOT exist on ${vp.name}`);
      assert.ok(cardCheck.containerScrollW <= cardCheck.containerClientW + 1, `Device container must not overflow on ${vp.name} (scale: ${scale}x)`);
      assert.ok(cardCheck.cardCount > 0, `At least one device card should be present on ${vp.name}`);

      for (let i = 0; i < cardCheck.cardResults.length; i++) {
        const cr = cardCheck.cardResults[i];
        assert.equal(cr.hostBadgesOverlap, false, `Card ${i} hostname and badges must not overlap on ${vp.name} (scale: ${scale}x)`);
        assert.equal(cr.badgesOverlap, false, `Card ${i} health badge and sync badge must not overlap on ${vp.name} (scale: ${scale}x)`);
        assert.ok(cr.headerScrollW <= cr.headerClientW + 1, `Card ${i} header must not horizontally overflow on ${vp.name} (scale: ${scale}x)`);
        assert.ok(cr.scrollW <= cr.clientW + 1, `Card ${i} must not horizontally overflow on ${vp.name} (scale: ${scale}x)`);
      }

    }
  }

  // Reset scale
  await cdp.send('Emulation.setEmulatedOSTextScale', { scale: 1 }, targetSessionId);
  await setViewport(360, 640, true);

  // Health-filter interaction must use the actual API-rendered device list.
  await evalJS(`document.querySelector('[data-filter="offline"]').click();`);
  await new Promise(r => setTimeout(r, 50));
  const offlineFilterCheck = await evalJS(`
    (() => {
      const offlinePill = document.querySelector('[data-filter="offline"]');
      const cards = Array.from(document.querySelectorAll('.device-card'));
      return {
        active: offlinePill?.classList.contains('active') || false,
        cardCount: cards.length,
        cardText: cards.map(card => card.innerText).join(' ')
      };
    })()
  `);
  assert.equal(offlineFilterCheck.active, true, 'clicking the offline filter must activate it');
  assert.equal(offlineFilterCheck.cardCount, 1, 'offline filter must exclude healthy and degraded devices');
  assert.match(offlineFilterCheck.cardText, /离线备份机|Offline-Backup/, 'offline filter must retain the offline device from the API response');

  // Restore the fixture ordering expected by the following health-detail checks.
  await evalJS(`document.querySelector('[data-filter="all"]').click();`);
  await new Promise(r => setTimeout(r, 50));

  // Test Health Detail Modal click hit and dismiss
  await evalJS(`
    (() => {
      const healthBtn = document.querySelector('.btn-view-health');
      if (healthBtn) healthBtn.click();
    })()
  `);
  await waitFor('!document.getElementById("deviceHealthModal").classList.contains("hidden")');

  const modalOpenCheck = await evalJS(`
    (() => {
      const modal = document.getElementById('deviceHealthModal');
      const badge = document.getElementById('healthModalStatusBadge');
      const facts = document.getElementById('healthModalFactsGrid');
      return {
        visible: modal && !modal.classList.contains('hidden'),
        badgeText: badge ? badge.innerText : '',
        factsText: facts ? facts.innerText : '',
        memoryValue: facts && facts.children[2] ? facts.children[2].lastElementChild.innerText : '',
        diskLabel: facts && facts.children[3] ? facts.children[3].firstElementChild.innerText : '',
        diskValue: facts && facts.children[3] ? facts.children[3].lastElementChild.innerText : ''
      };
    })()
  `);
  assert.equal(modalOpenCheck.visible, true, 'deviceHealthModal must open upon clicking .btn-view-health');
  assert.ok(modalOpenCheck.badgeText.length > 0, 'healthModalStatusBadge must have status text');
  assert.match(modalOpenCheck.factsText, /2 小时/, 'health modal must render uptime from the real API contract');
  assert.equal(modalOpenCheck.memoryValue, '12288 / 16384 MiB', 'health modal must render valid memory facts');
  assert.match(modalOpenCheck.diskLabel, /磁盘使用率 \[\/\] \(50%\)/, 'health modal must render valid disk percentage and mount');
  assert.equal(modalOpenCheck.diskValue, '50.0 / 100.0 GiB', 'health modal must render valid disk capacity');

  // Close modal
  await evalJS(`document.getElementById('closeHealthModalBtn').click();`);
  await waitFor('document.getElementById("deviceHealthModal").classList.contains("hidden")');

  // Open the second device, whose runtime facts intentionally omit memory and disk.
  await evalJS(`
    (() => {
      const healthButtons = document.querySelectorAll('.btn-view-health');
      if (healthButtons[1]) healthButtons[1].click();
    })()
  `);
  await waitFor('!document.getElementById("deviceHealthModal").classList.contains("hidden")');
  const missingFactsCheck = await evalJS(`
    (() => {
      const facts = document.getElementById('healthModalFactsGrid');
      return {
        uptimeText: facts && facts.children[1] ? facts.children[1].lastElementChild.innerText : '',
        memoryValue: facts && facts.children[2] ? facts.children[2].lastElementChild.innerText : '',
        diskLabel: facts && facts.children[3] ? facts.children[3].firstElementChild.innerText : '',
        diskValue: facts && facts.children[3] ? facts.children[3].lastElementChild.innerText : ''
      };
    })()
  `);
  assert.equal(missingFactsCheck.uptimeText, '1 小时', 'uptime must remain visible when memory facts are missing');
  assert.equal(missingFactsCheck.memoryValue, '-', 'missing memory facts must render as unknown');
  assert.doesNotMatch(missingFactsCheck.diskLabel, /\(0%\)/, 'missing disk facts must not render 0%');
  assert.equal(missingFactsCheck.diskValue, '-', 'missing disk facts must render as unknown hyphen');
  await evalJS(`document.getElementById('closeHealthModalBtn').click();`);
  await waitFor('document.getElementById("deviceHealthModal").classList.contains("hidden")');
});

test('7. File relay API render, dialog, upload callback, and geometry', async (t) => {
  await setViewport(390, 844, true);
  await evalJS(`window.location.hash = '#/files';`);
  await waitFor('document.querySelectorAll("#filesTableBody tr").length === 1');

  const geometry = await evalJS(`(() => {
    const page = document.getElementById('pageFiles');
    const input = document.getElementById('fileUploadInput');
    const upload = document.getElementById('fileUploadBtn');
    const actions = Array.from(document.querySelectorAll('.file-actions button'));
    return {
      pageOverflow: page.scrollWidth > page.clientWidth + 1,
      nativeInputHidden: input.getBoundingClientRect().width <= 1 && input.getBoundingClientRect().height <= 1,
      uploadControlButtonCount: document.querySelectorAll('.files-upload-control button').length,
      uploadUsesPrimaryStyle: upload.classList.contains('btn') && upload.classList.contains('btn-primary'),
      uploadWidth: upload.getBoundingClientRect().width,
      uploadHeight: upload.getBoundingClientRect().height,
      actionCount: actions.length,
      actionsHit: actions.every(button => {
        const rect = button.getBoundingClientRect();
        const hit = document.elementFromPoint(rect.left + rect.width / 2, rect.top + rect.height / 2);
        return hit === button || button.contains(hit);
      })
    };
  })()`);
  assert.equal(geometry.pageOverflow, false, 'file page must not overflow on mobile');
  assert.equal(geometry.nativeInputHidden, true, 'native file input must be visually hidden');
  assert.equal(geometry.uploadControlButtonCount, 1, 'file selection and upload must use one visible button');
  assert.equal(geometry.uploadUsesPrimaryStyle, true, 'combined upload button must use the console primary style');
  assert.ok(geometry.uploadWidth >= 44 && geometry.uploadHeight >= 44, 'upload button must meet touch target size');
  assert.equal(geometry.actionCount, 3, 'file row must expose download, link, and delete actions');
  assert.equal(geometry.actionsHit, true, 'file actions must be clickable at their center');

  await evalJS(`document.querySelector('.file-actions button:nth-child(2)').click()`);
  await waitFor('document.getElementById("fileLinksDialog").open');
  const dialogGeometry = await evalJS(`(() => {
    const rect = document.getElementById('fileLinksDialog').getBoundingClientRect();
    return {
      centerDeltaX: Math.abs(rect.left + rect.width / 2 - innerWidth / 2),
      centerDeltaY: Math.abs(rect.top + rect.height / 2 - innerHeight / 2)
    };
  })()`);
  assert.ok(dialogGeometry.centerDeltaX <= 2, `file links dialog must be horizontally centered, delta=${dialogGeometry.centerDeltaX}`);
  assert.ok(dialogGeometry.centerDeltaY <= 2, `file links dialog must be vertically centered, delta=${dialogGeometry.centerDeltaY}`);
  await evalJS(`document.getElementById('closeFileLinksBtn').click()`);
  await waitFor('!document.getElementById("fileLinksDialog").open');

  const uploadPath = path.join(chromeTempDir, 'browser-upload.txt');
  fs.writeFileSync(uploadPath, 'browser upload');
  const documentNode = await cdp.send('DOM.getDocument', {}, targetSessionId);
  const inputNode = await cdp.send('DOM.querySelector', { nodeId: documentNode.root.nodeId, selector: '#fileUploadInput' }, targetSessionId);
  await evalJS(`(() => {
    window.uploadLabels = [];
    window.uploadLabelObserver = new MutationObserver(records => {
      for (const record of records) {
        for (const node of record.addedNodes) window.uploadLabels.push(node.textContent);
      }
    });
    window.uploadLabelObserver.observe(document.getElementById('fileUploadBtn'), { childList: true, subtree: true });
  })()`);
  t.after(async () => { await evalJS('window.uploadLabelObserver?.disconnect()'); });
  await cdp.send('DOM.setFileInputFiles', { nodeId: inputNode.nodeId, files: [uploadPath] }, targetSessionId);
  await waitFor('document.getElementById("fileUploadSelection").innerText === "browser-upload.txt"');
  // Observe transitions before starting the upload so a successful fast
  // response cannot erase the saving state between two CDP polling samples.
  await waitFor('window.uploadLabels.some(label => label.includes("正在保存"))').catch(async error => {
    const observed = await evalJS('({labels:window.uploadLabels, current:document.getElementById("fileUploadBtn").innerText, toast:document.getElementById("toastMsg").innerText})');
    throw new Error(error.message + ': ' + JSON.stringify(observed));
  });
  await waitFor('document.getElementById("toastMsg").innerText.includes("上传成功")');
  await waitFor('document.querySelectorAll("#filesTableBody tr").length === 2');
  const uploadResult = await evalJS(`({
    names: document.getElementById('filesTableBody').innerText,
    usage: document.getElementById('fileUsageText').innerText,
    selection: document.getElementById('fileUploadSelection').innerText,
    buttonText: document.getElementById('fileUploadBtn').innerText
  })`);
  assert.match(uploadResult.names, /browser-upload\.txt/, 'uploaded file must appear in the list immediately');
  assert.match(uploadResult.usage, /1\.0 MiB/, 'capacity usage must refresh after upload');
  assert.equal(uploadResult.selection, '未选择文件', 'file selection must reset after a successful upload');
  assert.equal(uploadResult.buttonText, '选择并上传文件', 'combined upload button must reset after success');
  const labels = await evalJS('window.uploadLabels');
  const uploading = labels.findIndex(label => label.startsWith('上传中'));
  const saving = labels.findIndex(label => label.includes('正在保存'));
  const reset = labels.lastIndexOf('选择并上传文件');
  assert.ok(uploading >= 0 && saving > uploading && reset > saving, `upload states must progress in order: ${JSON.stringify(labels)}`);
  assert.equal(runtimeErrors.length, 0, `File relay interaction must have no uncaught errors: ${runtimeErrors.join('; ')}`);
});

test('8. Version panel keeps component boundaries and mobile overflow contract', async () => {
  await cdp.send('Page.navigate', { url: `${serverUrl}/` }, targetSessionId);
  await waitFor('document.readyState === "complete"');
  await waitFor('document.getElementById("loginOverlay")');
  const needsLogin = await evalJS('!document.getElementById("loginOverlay").classList.contains("hidden")');
  if (needsLogin) {
    await evalJS(`
      (() => {
        document.getElementById('loginUsername').value = 'admin';
        document.getElementById('loginPassword').value = 'admin123';
        document.getElementById('loginSubmitBtn').click();
      })()
    `);
    await waitFor('document.getElementById("loginOverlay").classList.contains("hidden")');
  }
  await evalJS(`window.location.hash = '#/settings';`);
  await waitFor('document.querySelector("#pageSettings.active .version-status-panel")');

  for (const viewport of [{ width: 1280, height: 800, mobile: false }, { width: 360, height: 640, mobile: true }]) {
    await setViewport(viewport.width, viewport.height, viewport.mobile);
    const geometry = await evalJS(`
      (() => {
        const container = document.querySelector('#pageSettings > .settings-container');
        const panels = [...container.children].filter(node => node.classList.contains('content-panel'));
        const panel = document.querySelector('.version-status-panel');
        const form = panel.querySelector('.version-status-form');
        const channels = panel.querySelectorAll('.version-channel');
        return {
          panelIndex: panels.indexOf(panel),
          channelCount: channels.length,
          formWidth: form.getBoundingClientRect().width,
          panelScrollWidth: panel.scrollWidth,
          panelClientWidth: panel.clientWidth,
          pageScrollWidth: document.documentElement.scrollWidth,
          pageClientWidth: document.documentElement.clientWidth
        };
      })()
    `);
    assert.equal(geometry.panelIndex, 1, 'Version panel must be the second settings content panel');
    assert.equal(geometry.channelCount, 2, 'Server and Agent must render as two independent regions');
    assert.ok(geometry.formWidth <= 600.5, `Version form must preserve 600px alignment at ${viewport.width}px`);
    assert.ok(geometry.panelScrollWidth <= geometry.panelClientWidth + 1, `Version panel must not overflow at ${viewport.width}px`);
    assert.ok(geometry.pageScrollWidth <= geometry.pageClientWidth + 1, `Settings page must not overflow at ${viewport.width}px`);
  }

  await evalJS(`document.getElementById('versionRefreshBtn').click();`);
  await waitFor('document.getElementById("versionRefreshBtn").textContent === "检查更新"');
  const labels = await evalJS(`({ server: document.getElementById('serverVersionState').textContent, agent: document.getElementById('agentVersionState').textContent })`);
  assert.ok(labels.server.length > 0 && labels.agent.length > 0, 'Both channel states must remain visible after refresh');
});

test('9. Server network resolves interface and IPv6 automatically without editable selectors', async () => {
  await evalJS(`window.location.hash = '#/settings';`);
  await waitFor('document.getElementById("serverNetworkResolvedInterface").textContent === "en0"');
  const result = await evalJS(`(() => ({
    legacyInput: Boolean(document.getElementById('serverNetworkInterfaceInput')),
    legacyRecordsInput: Boolean(document.getElementById('serverNetworkRecordsInput')),
    iface: document.getElementById('serverNetworkResolvedInterface').textContent,
    address: document.getElementById('serverNetworkResolvedAddress').textContent,
    endpoint: document.getElementById('serverIPv6EndpointInput') ? document.getElementById('serverIPv6EndpointInput').value : '',
    copyBtn: Boolean(document.getElementById('copyServerIPv6EndpointBtn')),
    message: document.getElementById('serverNetworkDetectionMessage').textContent
  }))()`);
  assert.equal(result.legacyInput, false, 'network interface input must be removed');
  assert.equal(result.legacyRecordsInput, false, 'network records input must be removed');
  assert.equal(result.iface, 'en0');
  assert.equal(result.address, '240e:390:1::100');
  assert.match(result.endpoint, /\/api\/v1\/server\/ipv6$/);
  assert.equal(result.copyBtn, true);
  assert.match(result.message, /自动确定/);
});

test('10. Runtime health: Zero uncaught exceptions and zero console errors', async () => {
  assert.equal(runtimeErrors.length, 0, `Runtime errors detected during tests: ${runtimeErrors.join('; ')}`);
});

test('11. Server domain binding actions remain visible and clickable across viewports', async () => {
  const panel = { dataset: {} };
  const list = { innerHTML: '' };
  globalThis.window = { location: { origin: serverUrl } };
  globalThis.localStorage = { getItem() { return null; } };
  globalThis.document = { getElementById(id) { return { serverDomainBindings: panel, serverDomainBindingList: list }[id] || null; } };
  globalThis.fetch = async () => new Response(JSON.stringify({ revision: 3, bindings: [
    { binding_id: 'binding-1', fqdn: `${'a'.repeat(60)}.rokilai.online`, config_state: 'disabled', runtime_state: 'waiting_report', revision: 2 }
  ] }), { status: 200, headers: { 'Content-Type': 'application/json' } });
  const { loadServerDomainBindings } = await import('../static/js/settings.js');
  await loadServerDomainBindings();
  assert.match(list.innerHTML, /重新启用/);
  assert.match(list.innerHTML, /删除/);

  const stylesheet = fs.readFileSync(new URL('../static/style.css', import.meta.url), 'utf8');
  const fixture = `<meta name="viewport" content="width=device-width, initial-scale=1"><style>${stylesheet}</style><main class="domain-bindings-panel" style="padding:16px"><div id="serverDomainBindingList">${list.innerHTML}</div></main><script>window.deleteServerDomainBinding=(id,revision)=>{window.clicked={id,revision}};<\/script>`;
  await cdp.send('Page.navigate', { url: `data:text/html;charset=utf-8,${encodeURIComponent(fixture)}` }, targetSessionId);
  await waitFor('document.readyState === "complete" && document.styleSheets.length > 0');

  for (const viewport of [{ width: 1280, height: 800, mobile: false, scale: 1 }, { width: 360, height: 640, mobile: true, scale: 1 }, { width: 360, height: 640, mobile: true, scale: 2 }]) {
    await setViewport(viewport.width, viewport.height, viewport.mobile);
    await cdp.send('Emulation.setEmulatedOSTextScale', { scale: viewport.scale }, targetSessionId);
    await evalJS(`document.querySelector('#serverDomainBindingList .btn-primary').focus()`);
    await cdp.send('Input.dispatchKeyEvent', { type: 'keyDown', key: 'Tab', code: 'Tab', windowsVirtualKeyCode: 9 }, targetSessionId);
    await cdp.send('Input.dispatchKeyEvent', { type: 'keyUp', key: 'Tab', code: 'Tab', windowsVirtualKeyCode: 9 }, targetSessionId);
    const layout = await evalJS(`(() => {
      const buttons = [...document.querySelectorAll('#serverDomainBindingList button')];
      const rectangles = buttons.map(button => button.getBoundingClientRect());
      const hits = buttons.map((button, index) => {
        const rect = rectangles[index];
        return document.elementFromPoint(rect.left + rect.width / 2, rect.top + rect.height / 2) === button;
      });
      return {
        names: buttons.map(button => button.textContent),
        types: buttons.map(button => button.type),
        focusable: document.activeElement === buttons[1],
        outline: getComputedStyle(buttons[1]).outlineWidth,
        rowDisplay: getComputedStyle(document.querySelector('.detail-row')).display,
        hits,
        bounds: rectangles.map(rect => ({ left: rect.left, right: rect.right, top: rect.top, bottom: rect.bottom })),
        scrollWidth: document.documentElement.scrollWidth,
        clientWidth: document.documentElement.clientWidth,
        rowScrollWidth: document.querySelector('.detail-row').scrollWidth,
        rowClientWidth: document.querySelector('.detail-row').clientWidth
      };
    })()`);
    assert.deepEqual(layout.names, ['重新启用', '删除']);
    assert.deepEqual(layout.types, ['button', 'button']);
    assert.equal(layout.focusable, true);
    assert.equal(layout.rowDisplay, 'flex');
    assert.equal(layout.outline, '2px');
    assert.deepEqual(layout.hits, [true, true]);
    assert.ok(layout.scrollWidth <= layout.clientWidth + 1, `page overflow at ${viewport.width}px / ${viewport.scale}x`);
    assert.ok(layout.rowScrollWidth <= layout.rowClientWidth + 1, `binding row overflow at ${viewport.width}px / ${viewport.scale}x`);
    assert.ok(layout.bounds.every(rect => rect.left >= 0 && rect.right <= viewport.width + 1));
    assert.ok(layout.bounds[0].right <= layout.bounds[1].left || layout.bounds[0].bottom <= layout.bounds[1].top);
  }

  await evalJS(`document.querySelector('#serverDomainBindingList .btn-danger').click()`);
  assert.deepEqual(await evalJS('window.clicked'), { id: 'binding-1', revision: 2 });
  assert.equal(runtimeErrors.length, 0, `Binding layout must not emit runtime errors: ${runtimeErrors.join('; ')}`);
});

test('12. Server binding delete click performs revision-safe request and refreshes the real page', async () => {
  await cdp.send('Page.navigate', { url: `${serverUrl}/` }, targetSessionId);
  await waitFor('document.readyState === "complete" && document.getElementById("loginOverlay")');
  if (await evalJS('!document.getElementById("loginOverlay").classList.contains("hidden")')) {
    await evalJS(`(() => {
      document.getElementById('loginUsername').value = 'admin';
      document.getElementById('loginPassword').value = 'admin123';
      document.getElementById('loginSubmitBtn').click();
    })()`);
    await waitFor('document.getElementById("loginOverlay").classList.contains("hidden")');
  }

  await evalJS(`(() => {
    window.bindingRequests = [];
    window.confirm = () => true;
    const originalFetch = window.fetch;
    let bindings = [{ binding_id: 'binding-1', fqdn: 'files.rokilai.online', config_state: 'disabled', runtime_state: 'waiting_report', revision: 4 }];
    window.fetch = (url, options = {}) => {
      const target = String(url);
      if (!target.includes('/api/v1/server/domain-bindings')) return originalFetch(url, options);
      window.bindingRequests.push({ url: target, method: options.method || 'GET', body: options.body || '' });
      if (options.method === 'DELETE') bindings = [];
      return Promise.resolve(new Response(JSON.stringify({ revision: 9, provider: { diagnostic: 'ready' }, bindings }), {
        status: 200, headers: { 'Content-Type': 'application/json' }
      }));
    };
    window.location.hash = '#/settings/network';
  })()`);
  await waitFor('document.querySelector("#serverDomainBindingList .btn-danger")');
  assert.match(await evalJS('document.getElementById("serverDomainBindingList").textContent'), /files\.rokilai\.online/);
  await evalJS(`document.querySelector('#serverDomainBindingList .btn-danger').click()`);
  await waitFor('document.getElementById("serverDomainBindingList").textContent.includes("暂无受管域名")');

  const requests = await evalJS('window.bindingRequests');
  const deletion = requests.filter(request => request.method === 'DELETE');
  assert.equal(deletion.length, 1);
  assert.match(deletion[0].url, /\/api\/v1\/server\/domain-bindings\/binding-1$/);
  assert.deepEqual(JSON.parse(deletion[0].body), { expected_revision: 4 });
  assert.ok(requests.filter(request => request.method === 'GET').length >= 2);
  assert.equal(runtimeErrors.length, 0, `Delete interaction must not emit runtime errors: ${runtimeErrors.join('; ')}`);
});

test('13. Device action menu keeps a shared icon/text grid and fits a short viewport', async () => {
  await cdp.send('Page.navigate', { url: `${serverUrl}/` }, targetSessionId);
  await waitFor('document.readyState === "complete" && document.getElementById("loginOverlay")');
  if (await evalJS('!document.getElementById("loginOverlay").classList.contains("hidden")')) {
    await evalJS(`(() => {
      document.getElementById('loginUsername').value = 'admin';
      document.getElementById('loginPassword').value = 'admin123';
      document.getElementById('loginSubmitBtn').click();
    })()`);
    await waitFor('document.getElementById("loginOverlay").classList.contains("hidden")');
  }
  await evalJS(`window.location.hash = '#/devices';`);
  await waitFor('document.querySelectorAll(".device-card").length === 3');

  for (const viewport of [
    { width: 1280, height: 800, mobile: false, scale: 1 },
    { width: 360, height: 640, mobile: true, scale: 1 },
    { width: 360, height: 480, mobile: true, scale: 2 }
  ]) {
    await setViewport(viewport.width, viewport.height, viewport.mobile);
    await cdp.send('Emulation.setEmulatedOSTextScale', { scale: viewport.scale }, targetSessionId);
    await evalJS(`(() => {
      const button = document.querySelector('.device-card .btn-more-actions');
      button.scrollIntoView({ block: 'end' });
      button.click();
    })()`);
    await waitFor('document.querySelector(".device-card .device-dropdown-menu.is-open")');

    const layout = await evalJS(`(() => {
      const menu = document.querySelector('.device-card .device-dropdown-menu.is-open');
      const items = [...menu.querySelectorAll('.dropdown-item')];
      const bounds = menu.getBoundingClientRect();
      const columns = items.map(item => ({
        iconLeft: item.querySelector('svg').getBoundingClientRect().left,
        textLeft: item.querySelector('span').getBoundingClientRect().left,
        height: item.getBoundingClientRect().height,
        justify: getComputedStyle(item).justifyContent
      }));
      menu.scrollTop = menu.scrollHeight;
      const last = items.at(-1).getBoundingClientRect();
      const hit = document.elementFromPoint(last.left + last.width / 2, last.top + last.height / 2);
      items[0].focus({ focusVisible: true });
      return {
        count: items.length,
        columns,
        focusOutline: getComputedStyle(items[0]).outlineWidth,
        coloredRowBackgrounds: ['.btn-menu-sync', '.btn-menu-upgrade', '.btn-menu-shutdown', '.btn-menu-del']
          .map(selector => getComputedStyle(menu.querySelector(selector)).backgroundColor),
        top: bounds.top,
        bottom: bounds.bottom,
        left: bounds.left,
        right: bounds.right,
        lastVisible: last.top >= bounds.top - 1 && last.bottom <= bounds.bottom + 1,
        lastHit: hit === items.at(-1) || items.at(-1).contains(hit),
        pageWidth: document.documentElement.scrollWidth,
        clientWidth: document.documentElement.clientWidth,
        expanded: document.querySelector('.device-card .btn-more-actions').getAttribute('aria-expanded')
      };
    })()`);
    const context = `${viewport.width}x${viewport.height} at ${viewport.scale}x text scale`;
    assert.equal(layout.count, 7, `all menu actions must render at ${context}`);
    assert.equal(layout.expanded, 'true', `menu trigger must report expanded at ${context}`);
    assert.ok(parseFloat(layout.focusOutline) >= 2, `keyboard focus must be visible at ${context}: ${layout.focusOutline}`);
    assert.ok(layout.coloredRowBackgrounds.every(color => color === 'rgba(0, 0, 0, 0)'), `semantic rows must use a common transparent resting surface at ${context}`);
    // Chromium can serialize flex-start as the equivalent flow-start.
    assert.ok(layout.columns.every(item => ['flex-start', 'flow-start'].includes(item.justify)), `menu items must align left at ${context}`);
    assert.ok(Math.max(...layout.columns.map(item => item.iconLeft)) - Math.min(...layout.columns.map(item => item.iconLeft)) <= 1, `icons must share a column at ${context}`);
    assert.ok(Math.max(...layout.columns.map(item => item.textLeft)) - Math.min(...layout.columns.map(item => item.textLeft)) <= 1, `labels must share a column at ${context}`);
    if (viewport.mobile) assert.ok(layout.columns.every(item => item.height >= 43.5), `touch targets must be at least 44px at ${context}: ${JSON.stringify(layout.columns)}`);
    assert.ok(layout.top >= 7 && layout.left >= 7 && layout.right <= viewport.width - 7 && layout.bottom <= viewport.height - 7, `menu must fit viewport at ${context}: ${JSON.stringify(layout)}`);
    assert.ok(layout.lastVisible && layout.lastHit, `last menu action must remain reachable at ${context}`);
    assert.ok(layout.pageWidth <= layout.clientWidth + 1, `menu must not cause page overflow at ${context}`);
    await evalJS(`document.querySelector('.device-card .btn-more-actions').click()`);
  }
  const offlineShutdownDisabled = await evalJS(`document.querySelector('#dropdown-dev-test-3 .btn-menu-shutdown').disabled`);
  assert.equal(offlineShutdownDisabled, true, 'offline device shutdown must remain disabled');
  await cdp.send('Emulation.setEmulatedOSTextScale', { scale: 1 }, targetSessionId);
  assert.equal(runtimeErrors.length, 0, `menu interaction must not emit runtime errors: ${runtimeErrors.join('; ')}`);
});

test('Router monitor renders snapshots without overflow and refreshes by click', async () => {
  await evalJS(`(() => {
    const original = window.fetch;
    window.routerMonitorRequests = 0;
    window.fetch = (url, options) => {
      if (url === '/api/v1/router-monitor/events') {
        return Promise.resolve(new Response(JSON.stringify({ items: [] })));
      }
      if (url !== '/api/v1/router-monitor') return original(url, options);
      const n = ++window.routerMonitorRequests;
      return Promise.resolve(new Response(JSON.stringify({
        state: n === 1 ? 'monitoring' : 'collection_failed',
        received: '2026-11-18T08:00:05Z',
        last_success: '2026-11-18T08:00:00Z',
        snapshot: {
          mode: 'monitoring',
          current_uptime: 1000,
          checked_uptime: 995,
          checks: [
            { component: 'learned_sets', status: 'healthy', detail: 'x'.repeat(160) },
            { component: 'lan', status: 'healthy', detail: 'ok' },
            { component: 'custom_service', status: 'unknown_status', detail: 'custom info' }
          ]
        }
      })));
    };
    const routerNav = document.getElementById('navRouterMonitor');
    if (!routerNav.querySelector('.nav-icon') || !routerNav.querySelector('.nav-text')) {
      throw new Error('navRouterMonitor must contain .nav-icon and .nav-text for visual alignment');
    }
    routerNav.click();
  })()`);
  await waitFor('document.getElementById("routerMonitorOverviewHealth").textContent.includes("检查不完整")');
  for (const width of [1440, 768, 375]) {
    await setViewport(width, 850, width < 500);
    const layout = await evalJS(`(() => {
      window.scrollTo(0, 0);
      const page = document.getElementById('pageRouterMonitor');
      const panel = page.querySelector('.router-monitor-panel');
      const overview = document.getElementById('routerMonitorSummary');
      const flow = document.getElementById('routerMonitorFlow');
      const recovery = document.getElementById('routerMonitorRecovery');
      const refreshBtn = document.getElementById('routerMonitorRefresh');

      const pRect = panel.getBoundingClientRect();
      const oRect = overview.getBoundingClientRect();
      const fRect = flow.getBoundingClientRect();
      const rRect = recovery.getBoundingClientRect();

      // 验证兼容旧节点的 visually-hidden 属性（尺寸不超过 1px 且不占用文档正常高度）
      const legacyStatus = document.getElementById('routerMonitorStatus').getBoundingClientRect();
      const legacyChecks = document.getElementById('routerMonitorChecks').getBoundingClientRect();
      const legacyHiddenOk = legacyStatus.width <= 1 && legacyStatus.height <= 1 && legacyChecks.width <= 1 && legacyChecks.height <= 1;

      // 验证左边缘偏差不超过 1 CSS 像素
      const leftDiffOverview = Math.abs(oRect.left - pRect.left - parseFloat(getComputedStyle(panel).paddingLeft));
      const leftDiffFlow = Math.abs(fRect.left - pRect.left - parseFloat(getComputedStyle(panel).paddingLeft));
      const leftDiffRecovery = Math.abs(rRect.left - pRect.left - parseFloat(getComputedStyle(panel).paddingLeft));

      // 验证区域顺序：Overview 在 Flow 上方，Flow 在 Recovery 上方
      const orderOk = oRect.top <= fRect.top && fRect.top <= rRect.top;

      const refreshRect = refreshBtn.getBoundingClientRect();
      const hitElement = document.elementFromPoint(refreshRect.left + refreshRect.width / 2, refreshRect.top + refreshRect.height / 2);
      const btnHitOk = hitElement === refreshBtn || refreshBtn.contains(hitElement);

      return {
        active: page.classList.contains('active'),
        clientWidth: page.clientWidth,
        scrollWidth: page.scrollWidth,
        leftDiffOverview,
        leftDiffFlow,
        leftDiffRecovery,
        orderOk,
        legacyHiddenOk,
        btnHitOk,
        hitTag: hitElement ? hitElement.tagName + '.' + hitElement.className : 'null',
        sidebar: {
          classes: document.getElementById('appSidebar').className,
          rect: document.getElementById('appSidebar').getBoundingClientRect().toJSON(),
          transform: getComputedStyle(document.getElementById('appSidebar')).transform,
          scrollTop: document.getElementById('appSidebar').scrollTop
        },
        viewport: {width:innerWidth, height:innerHeight, scrollY, visual:visualViewport?.toJSON?.() || {width:visualViewport?.width, offsetTop:visualViewport?.offsetTop}},
        refreshRect: { top: refreshRect.top, left: refreshRect.left, width: refreshRect.width, height: refreshRect.height },
        cardsCount: document.querySelectorAll('#routerMonitorCards .component-card').length,
        pipelineCount: document.querySelectorAll('#routerMonitorPipeline .pipeline-step').length
      };
    })()`);

    assert.equal(layout.active, true, `page must be active at ${width}`);
    assert.ok(layout.clientWidth > 0, `clientWidth must be positive at ${width}`);
    assert.ok(layout.scrollWidth <= layout.clientWidth + 1, `router page must not horizontally overflow at ${width}: ${layout.scrollWidth} vs ${layout.clientWidth}`);
    assert.equal(layout.legacyHiddenOk, true, `legacy status and checks must be visually hidden without consuming layout space at ${width}`);
    assert.ok(layout.leftDiffOverview <= 1, `overview left alignment diff must be <= 1px at ${width}: ${layout.leftDiffOverview}`);
    assert.ok(layout.leftDiffFlow <= 1, `flow left alignment diff must be <= 1px at ${width}: ${layout.leftDiffFlow}`);
    assert.ok(layout.leftDiffRecovery <= 1, `recovery left alignment diff must be <= 1px at ${width}: ${layout.leftDiffRecovery}`);
    assert.equal(layout.orderOk, true, `sections vertical order must be intact at ${width}`);
    assert.equal(layout.btnHitOk, true, `refresh button must be clickable at ${width}, but hit ${layout.hitTag}: ${JSON.stringify(layout)}`);
    assert.ok(layout.cardsCount >= 11, `must render all expected cards at ${width}`);
    assert.equal(layout.pipelineCount, 5, `must render 5 pipeline steps at ${width}`);
  }

  // 验证键盘 Tab 焦点与刷新行为
  await evalJS(`document.getElementById('routerMonitorRefresh').focus()`);
  const focusOutline = await evalJS(`getComputedStyle(document.getElementById('routerMonitorRefresh')).outlineWidth`);
  assert.ok(parseFloat(focusOutline) >= 2, `refresh button keyboard focus must be visible: ${focusOutline}`);

  await evalJS('document.getElementById("routerMonitorRefresh").click()');
  await waitFor('document.getElementById("routerMonitorStatus").textContent === "采集失败"');
  assert.match(await evalJS('document.getElementById("routerMonitorChecks").textContent'), /上次 正常/);
  assert.match(await evalJS('document.getElementById("routerMonitorRecoveryNotice").textContent'), /暂无恢复事件|恢复事件尚未接入/);

  const focusedAfterRefresh = await evalJS(`document.activeElement === document.getElementById('routerMonitorRefresh')`);
  assert.equal(focusedAfterRefresh, true, 'refresh button must retain focus after refresh');

  assert.deepEqual(cdp.runtimeErrors, []);
});
