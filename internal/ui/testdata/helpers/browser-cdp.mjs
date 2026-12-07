import assert from 'node:assert/strict';
import cp from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';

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

export function createBrowserContext() {
  const ctx = {
    serverUrl: process.env.TEST_SERVER_URL || 'http://127.0.0.1:8888',
    chromeProcess: null,
    chromeTempDir: null,
    cdp: null,
    targetSessionId: null,
    runtimeErrors: [],
    evalJS: (expr) => evalJS(ctx, expr),
    waitFor: (expr, ms) => waitFor(ctx, expr, ms),
    waitForSidebarPosition: () => waitForSidebarPosition(ctx),
    setViewport: (w, h, m, dpr) => setViewport(ctx, w, h, m, dpr),
  };
  return ctx;
}

export async function setupBrowser(ctx) {
  const chromePath = findChromeBinary();
  ctx.chromeTempDir = fs.mkdtempSync(path.join(os.tmpdir(), 'homeagent-cdp-test-'));
  const chromeProcess = cp.spawn(chromePath, [
    '--headless=new',
    '--remote-debugging-port=0',
    `--user-data-dir=${ctx.chromeTempDir}`,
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
  ctx.chromeProcess = chromeProcess;
  const chromeTempDir = ctx.chromeTempDir;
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
  ctx.cdp = new CDPClient(wsUrl);
  await ctx.cdp.connect();
  const version = await ctx.cdp.send('Browser.getVersion');
  assert.ok(version.product.includes('Chrome') || version.product.includes('Chromium'), 'Browser must be Chrome/Chromium');
  const targetRes = await ctx.cdp.send('Target.createTarget', { url: 'about:blank' });
  const targetId = targetRes.targetId || targetRes.result?.targetId;
  const attachRes = await ctx.cdp.send('Target.attachToTarget', { targetId, flatten: true });
  ctx.targetSessionId = attachRes.sessionId || attachRes.result?.sessionId;
  await ctx.cdp.send('Page.enable', {}, ctx.targetSessionId);
  await ctx.cdp.send('Runtime.enable', {}, ctx.targetSessionId);
  await ctx.cdp.send('DOM.enable', {}, ctx.targetSessionId);
  await ctx.cdp.send('Accessibility.enable', {}, ctx.targetSessionId);
  const scaleProbe = await ctx.cdp.send('Emulation.setEmulatedOSTextScale', { scale: 2 }, ctx.targetSessionId);
  assert.ok(scaleProbe, 'CDP protocol probe for Emulation.setEmulatedOSTextScale must succeed');
  ctx.cdp.on('Runtime.exceptionThrown', (params) => {
    const text = params.exceptionDetails?.exception?.description || params.exceptionDetails?.text || 'Unknown exception';
    ctx.runtimeErrors.push(`Uncaught Exception: ${text}`);
  });
  ctx.cdp.on('Runtime.consoleAPICalled', (params) => {
    if (params.type === 'error') {
      const msg = params.args.map(a => a.value || a.description || JSON.stringify(a)).join(' ');
      ctx.runtimeErrors.push(`Console Error: ${msg}`);
    }
  });
}

export async function teardownBrowser(ctx) {
  if (ctx.cdp) {
    try { await ctx.cdp.send('Browser.close'); ctx.cdp.close(); } catch (_) {}
  }
  if (ctx.chromeProcess && ctx.chromeProcess.exitCode === null) {
    try {
      ctx.chromeProcess.kill('SIGKILL');
      await new Promise(r => { ctx.chromeProcess.once('exit', r); setTimeout(r, 1000); });
    } catch (_) {}
  }
  if (ctx.chromeTempDir && fs.existsSync(ctx.chromeTempDir)) {
    try { fs.rmSync(ctx.chromeTempDir, { recursive: true, force: true }); } catch (_) {}
  }
}

async function evalJS(ctx, expr) {
  const res = await ctx.cdp.send('Runtime.evaluate', { expression: expr, returnByValue: true, awaitPromise: true }, ctx.targetSessionId);
  if (res.exceptionDetails) throw new Error(`Eval failed for "${expr}": ${res.exceptionDetails.text}`);
  if (res.result && 'value' in res.result) return res.result.value;
  return res.value;
}

async function waitFor(ctx, expr, timeoutMs = 5000) {
  const start = Date.now();
  while (Date.now() - start < timeoutMs) {
    try {
      const val = await evalJS(ctx, `(() => { try { return Boolean(${expr}); } catch (_) { return false; } })()`);
      if (val) return val;
    } catch (_) {}
    await new Promise(r => setTimeout(r, 50));
  }
  throw new Error(`Timeout waiting for expression: ${expr}`);
}

async function waitForSidebarPosition(ctx) {
  await waitFor(ctx, `(() => {
    const sidebar = document.getElementById('appSidebar');
    if (!sidebar) return true;
    const rect = sidebar.getBoundingClientRect();
    const hidden = matchMedia('(max-width: 900px)').matches && !sidebar.classList.contains('open');
    const expectedLeft = hidden ? -rect.width : 0;
    return Math.abs(rect.left - expectedLeft) <= 0.5;
  })()`);
}

async function setViewport(ctx, width, height, mobile = true, deviceScaleFactor = 2) {
  await ctx.cdp.send('Emulation.setDeviceMetricsOverride', { width, height, deviceScaleFactor, mobile }, ctx.targetSessionId);
  await new Promise(r => setTimeout(r, 300));
  await waitForSidebarPosition(ctx);
}
