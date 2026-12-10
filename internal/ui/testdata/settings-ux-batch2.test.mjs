import test from 'node:test';
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { readStyleCSS } from './helpers/assets.mjs';
import { makeEl } from './helpers/dom-mock.mjs';

globalThis.window = { location: { origin: 'http://homeagent.test', hash: '#/settings' }, addEventListener() {} };
globalThis.localStorage = { getItem() { return null; }, setItem() {}, removeItem() {} };

function makeNode(extra = {}) {
  const base = makeEl(extra);
  return {
    ...base,
    getAttribute(k) { return this[k] ?? null; }
  };
}

test('formatDomainBindingState maps states to Chinese while preserving raw enums in title for server and device bindings', async () => {
  const { formatDomainBindingState } = await import('../static/js/devices/status-labels.js');
  assert.deepEqual(formatDomainBindingState('observing', 'waiting_report'), {
    text: '观察中 · 等待上报',
    raw: 'observing / waiting_report'
  });
  assert.deepEqual(formatDomainBindingState('enabled', 'synced'), {
    text: '已启用 · 已同步',
    raw: 'enabled / synced'
  });
  assert.deepEqual(formatDomainBindingState('disabled', 'drifted'), {
    text: '已禁用 · 记录漂移',
    raw: 'disabled / drifted'
  });

  const list = makeNode({ id: 'serverDomainBindingList' });
  const devList = makeNode({ id: 'deviceDomainBindingList' });
  const srvPanel = makeNode({ id: 'serverDomainBindings', dataset: {} });
  const devPanel = makeNode({ id: 'deviceDomainBindings', dataset: { deviceId: 'dev-1' } });
  globalThis.document = {
    getElementById: id => ({
      serverDomainBindings: srvPanel,
      serverDomainBindingProvider: makeNode(),
      serverDomainBindingList: list,
      deviceDomainBindings: devPanel,
      deviceDomainBindingList: devList
    }[id] || null)
  };
  globalThis.fetch = async () => new Response(JSON.stringify({
    revision: 2,
    provider: { diagnostic: 'ready' },
    bindings: [{ binding_id: 'b1', fqdn: 'home.rokilai.online', config_state: 'observing', runtime_state: 'error', revision: 1 }]
  }), { status: 200 });

  const { state } = await import('../static/js/state.js');
  const { loadServerDomainBindings } = await import('../static/js/settings-domain-bindings.js');
  const { loadDeviceDomainBindings } = await import('../static/js/devices/actions-domain-bindings.js');
  const savedState = { ...state };
  try {
    state.currentUser = { role: 'owner' };
    await loadServerDomainBindings();
    assert.match(list.innerHTML, /title="observing \/ error">观察中 · 同步异常<\/div>/);

    await loadDeviceDomainBindings('dev-1');
    assert.match(devList.innerHTML, /title="observing \/ error">观察中 · 同步异常<\/div>/);
  } finally {
    Object.assign(state, savedState);
  }
});

test('renderVersionStatus displays explicit serverUpgradeHint reasons and hides hint when upgradeable', async () => {
  const { state } = await import('../static/js/state.js');
  const { renderVersionStatus } = await import('../static/js/settings-version.js');
  const savedState = { ...state };

  const ids = [
    'serverCurrentVersion', 'aboutServerVersion', 'serverLatestVersion',
    'serverVersionState', 'serverVersionCheckedAt', 'agentLatestVersion',
    'agentVersionState', 'agentVersionCheckedAt', 'agentUpdateSummary',
    'agentBatchVersionSummary', 'serverUpgradeBtn', 'serverUpgradeHint', 'serverReleaseLink'
  ];
  const map = new Map(ids.map(id => [id, makeNode({ id, className: id === 'serverUpgradeHint' ? 'hidden' : '' })]));
  globalThis.document = { getElementById: id => map.get(id) || null };

  const baseData = {
    server: { status: 'available', current_version: 'v0.6.96', latest_version: 'v0.6.97', update_state: 'update_available', upgrade_supported: true },
    agent: { status: 'available', latest_version: 'v0.6.36', device_summary: { update_available: 1 } }
  };

  try {
    state.currentUser = { role: 'admin' };
    renderVersionStatus(baseData);
    assert.equal(map.get('serverUpgradeBtn').disabled, true);
    assert.equal(map.get('serverUpgradeHint').classList.contains('hidden'), false);
    assert.match(map.get('serverUpgradeHint').textContent, /仅系统所有者/);

    state.currentUser = { role: 'owner' };
    renderVersionStatus({ ...baseData, server: { ...baseData.server, upgrade_supported: false } });
    assert.equal(map.get('serverUpgradeBtn').disabled, true);
    assert.match(map.get('serverUpgradeHint').textContent, /监督器/);

    renderVersionStatus({ ...baseData, server: { ...baseData.server, update_state: 'current' } });
    assert.equal(map.get('serverUpgradeBtn').disabled, true);
    assert.match(map.get('serverUpgradeHint').textContent, /已是最新版本/);

    renderVersionStatus(baseData);
    assert.equal(map.get('serverUpgradeBtn').disabled, false);
    assert.equal(map.get('serverUpgradeHint').classList.contains('hidden'), true);
    assert.equal(map.get('serverUpgradeHint').textContent, '');
  } finally {
    Object.assign(state, savedState);
  }
});

test('saveFileSettings validates 1-365 integer range, toggles busy state, and sets toast levels', async () => {
  const savedSetTimeout = globalThis.setTimeout;
  globalThis.setTimeout = () => 1;
  const input = makeNode({ id: 'fileRetentionDaysInput', value: '0' });
  const button = makeNode({ id: 'saveFileSettingsBtn', textContent: '保存设置', disabled: false });
  const usage = makeNode({ id: 'fileSettingsUsage' });
  const feedback = makeNode({ id: 'fileRetentionFeedback' });
  const toast = makeNode({ id: 'toast' });
  const toastMsg = makeNode({ id: 'toastMsg' });
  globalThis.document = {
    getElementById: id => ({
      fileRetentionDaysInput: input,
      saveFileSettingsBtn: button,
      fileSettingsUsage: usage,
      fileRetentionFeedback: feedback,
      toast,
      toastMsg
    }[id] || null)
  };

  const { state } = await import('../static/js/state.js');
  const { saveFileSettings } = await import('../static/js/files.js');
  const savedState = { ...state };
  let fetchCalls = 0;
  let disabledDuringFetch = null;
  globalThis.fetch = async (url, opts = {}) => {
    fetchCalls++;
    if (opts.method === 'PUT') disabledDuringFetch = button.disabled;
    return new Response(JSON.stringify({ retention_days: 14, revision: 2, used_bytes: 0, quota_bytes: 1024 }), { status: 200 });
  };

  try {
    state.currentUser = { role: 'owner' };
    for (const bad of ['0', '366', '1.5', '', 'abc']) {
      input.value = bad;
      await saveFileSettings();
      assert.equal(fetchCalls, 0, `invalid value ${JSON.stringify(bad)} must not submit`);
      assert.equal(input.getAttribute('aria-invalid'), 'true');
      assert.equal(toast.classList.contains('toast-error'), true);
      assert.match(feedback.textContent, /1–365/);
    }

    input.value = '14';
    await saveFileSettings();
    assert.equal(fetchCalls, 2); // PUT + GET reload
    assert.equal(disabledDuringFetch, true);
    assert.equal(input.getAttribute('aria-invalid'), null);
    assert.equal(button.disabled, false);
    assert.equal(toast.classList.contains('toast-success'), true);
    assert.equal(feedback.textContent, '已保存');
  } finally {
    globalThis.setTimeout = savedSetTimeout;
    Object.assign(state, savedState);
  }
});

test('removes settings-network dead code and inline styles in pages-settings.html and github.js', async () => {
  const [tpl, networkSrc, githubSrc, css] = await Promise.all([
    readFile(new URL('../templates/pages-settings.html', import.meta.url), 'utf8'),
    readFile(new URL('../static/js/settings-network.js', import.meta.url), 'utf8'),
    readFile(new URL('../static/js/github.js', import.meta.url), 'utf8'),
    readStyleCSS()
  ]);

  for (const deadSymbol of ['saveServerNetworkSettings', 'serverNetworkEnabledSwitch', 'serverNetworkSaveBtn', 'serverNetworkRecordsInput']) {
    assert.equal(networkSrc.includes(deadSymbol), false, `settings-network.js must remove dead symbol ${deadSymbol}`);
  }

  const strippedTpl = tpl.replace('id="serverDomainBindingCnameFields" class="domain-binding-cname-row" style="display:none;"', '');
  assert.doesNotMatch(strippedTpl, /\bstyle="/);
  assert.doesNotMatch(githubSrc, /\bstyle="/);
  assert.match(tpl, /id="agentManageDevicesLink"[^>]*href="#\/devices"/);
  assert.match(css, /grid-template-columns:\s*repeat\(2,\s*minmax\(0,\s*1fr\)\)/);
});

test('loadServerNetworkSettings preserves resolved interface and address during background refresh', async () => {
  const { state } = await import('../static/js/state.js');
  const { loadServerNetworkSettings } = await import('../static/js/settings-network.js');

  const endpointInput = makeNode({ id: 'serverIPv6EndpointInput', value: '' });
  const badge = makeNode({ id: 'serverNetworkStatusBadge', textContent: '探测中', className: 'badge' });
  const iface = makeNode({ id: 'serverNetworkResolvedInterface', textContent: '-' });
  const address = makeNode({ id: 'serverNetworkResolvedAddress', textContent: '未解析' });
  const message = makeNode({ id: 'serverNetworkDetectionMessage', textContent: '' });

  const savedDocument = globalThis.document;
  const savedFetch = globalThis.fetch;
  const savedState = { ...state };

  const pendingResponses = [];
  globalThis.document = {
    getElementById: id => ({
      serverIPv6EndpointInput: endpointInput,
      serverNetworkStatusBadge: badge,
      serverNetworkResolvedInterface: iface,
      serverNetworkResolvedAddress: address,
      serverNetworkDetectionMessage: message
    }[id] || null)
  };
  globalThis.fetch = async (url) => {
    if (String(url).endsWith('/api/v1/server/network')) {
      return new Response(JSON.stringify({ status: 'standalone_detector' }), { status: 200 });
    }
    return new Promise((resolve) => {
      pendingResponses.push(resolve);
    });
  };

  try {
    state.serverHost = '';
    const firstLoad = loadServerNetworkSettings();
    await new Promise(resolve => setTimeout(resolve, 10));
    assert.equal(iface.textContent, '探测中', 'cold load should display probing placeholder');
    assert.equal(address.textContent, '探测中', 'cold load address should display probing placeholder');

    pendingResponses.shift()(new Response(JSON.stringify({
      status: 'ready',
      resolved_interface: 'en0',
      resolved_address: '240e:390:1::100'
    }), { status: 200 }));
    await firstLoad;

    assert.equal(iface.textContent, 'en0');
    assert.equal(address.textContent, '240e:390:1::100');
    assert.equal(badge.textContent, '探测正常');

    const secondLoad = loadServerNetworkSettings();
    await new Promise(resolve => setTimeout(resolve, 10));
    assert.equal(iface.textContent, 'en0', 'background refresh must not overwrite resolved interface with 探测中');
    assert.equal(address.textContent, '240e:390:1::100', 'background refresh must not overwrite resolved address with 探测中');
    assert.equal(badge.textContent, '探测正常');

    pendingResponses.shift()(new Response(JSON.stringify({
      status: 'ready',
      resolved_interface: 'eth0',
      resolved_address: '240e:390:1::200'
    }), { status: 200 }));
    await secondLoad;

    assert.equal(iface.textContent, 'eth0');
    assert.equal(address.textContent, '240e:390:1::200');
  } finally {
    globalThis.document = savedDocument;
    globalThis.fetch = savedFetch;
    Object.assign(state, savedState);
  }
});
