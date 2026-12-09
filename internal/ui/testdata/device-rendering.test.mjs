import test from 'node:test';
import assert from 'node:assert/strict';

function element(initial = {}) {
  return {
    innerHTML: '',
    innerText: '',
    value: '',
    title: '',
    className: '',
    classList: {
      add() {},
      remove() {},
      contains() { return false; }
    },
    ...initial
  };
}

test('a real device-list response replaces the loading state without render errors', async () => {
  const nodes = new Map([
    ['deviceContainer', element({
      innerHTML: '<div class="loading-state">正在拉取设备接入列表...</div>'
    })],
    ['deviceSearchInput', element()],
    ['dashboardDeviceSummary', element()],
    ['liveStatusText', element()]
  ]);

  globalThis.window = { location: { origin: 'http://homeagent.test' } };
  globalThis.localStorage = { getItem() { return null; } };
  globalThis.document = {
    getElementById(id) { return nodes.get(id) || null; },
    querySelectorAll() { return []; }
  };

  const apiResponse = {
    devices: [{
      id: 'macbook-pro-8-local-0e93c101',
      hostname: 'MacBook-Pro-8.local',
      alias: 'MacBook Pro',
      owner_username: 'roki',
      owner_user_id: 'usr_example',
      mac: '02:00:00:aa:bb:cc',
      agent_version: 'v0.5.4',
      os: 'darwin',
      arch: 'amd64',
      ssh_user: 'exampleuser',
      ssh_port: 22,
      addresses: ['192.168.50.174', '2001:db8:1234:10:cfd:54f6:b6bd:b196'],
      sync_status: 'synced',
      applied_hash: '7f1de429d25f72af51a698ff107e1e9f83f9d5c28078604c34ab1594dc2863da',
      github_sync_enabled: true,
      github_status: 'synced',
      connected: true,
      health: {
        status: 'degraded',
        reasons: [{
          code: 'agent_version_outdated',
          severity: 'warning',
          summary: 'Agent 版本落后于推荐版本'
        }]
      }
    }],
    server_hash: '7f1de429d25f72af51a698ff107e1e9f83f9d5c28078604c34ab1594dc2863da'
  };

  globalThis.fetch = async url => {
    assert.equal(url, '/api/v1/devices');
    return new Response(JSON.stringify(apiResponse), {
      status: 200,
      headers: { 'Content-Type': 'application/json' }
    });
  };

  const renderErrors = [];
  const originalConsoleError = console.error;
  console.error = (...args) => renderErrors.push(args);

  try {
    const { fetchDevices } = await import('../static/js/devices/actions.js');
    const { state } = await import('../static/js/state.js');

    await fetchDevices();

    assert.deepEqual(state.devices, apiResponse.devices);
    assert.equal(state.serverHash, apiResponse.server_hash);
    assert.equal(renderErrors.length, 0, `unexpected render errors: ${renderErrors.flat().join(' ')}`);
    assert.doesNotMatch(nodes.get('deviceContainer').innerHTML, /正在拉取设备接入列表/);
    assert.match(nodes.get('deviceContainer').innerHTML, /MacBook Pro/);
    assert.match(nodes.get('deviceContainer').innerHTML, /v0\.5\.4/);
    assert.match(nodes.get('deviceContainer').innerHTML, /macOS • amd64/);
    assert.doesNotMatch(nodes.get('deviceContainer').innerHTML, /usr_example/);
    assert.match(nodes.get('deviceContainer').innerHTML, /ssh exampleuser@192\.168\.50\.174/);
  } finally {
    console.error = originalConsoleError;
  }
});

test('device with succeeded sync_status is treated as synced in UI helpers', async () => {
  const { getDeviceSyncStatus, isDeviceSynced } = await import('../static/js/devices/render.js');

  const devSucceeded = { id: 'dev-1', sync_status: 'succeeded' };
  const devSynced = { id: 'dev-2', sync_status: 'synced' };
  const devPending = { id: 'dev-3', sync_status: 'pending' };
  const devEmpty = { id: 'dev-4' };

  assert.equal(getDeviceSyncStatus(devSucceeded), 'synced');
  assert.equal(isDeviceSynced(devSucceeded), true);

  assert.equal(getDeviceSyncStatus(devSynced), 'synced');
  assert.equal(isDeviceSynced(devSynced), true);

  assert.equal(getDeviceSyncStatus(devPending), 'pending');
  assert.equal(isDeviceSynced(devPending), false);

  assert.equal(getDeviceSyncStatus(devEmpty), 'pending');
  assert.equal(isDeviceSynced(devEmpty), false);
});

test('createDeviceCardHTML omits online-badge and retains health badge and sync badge (negative assertions)', async () => {
  const { createDeviceCardHTML } = await import('../static/js/devices/render.js');

  // Case 1: Online device
  const onlineDev = {
    id: 'dev-online-1',
    hostname: 'macbook.local',
    alias: '开发机',
    mac: '11:22:33:44:55:66',
    connected: true,
    sync_status: 'synced',
    health: { status: 'healthy', reasons: [] }
  };
  const htmlOnline = createDeviceCardHTML(onlineDev);
  assert.doesNotMatch(htmlOnline, /online-badge/i, 'Device card must NOT contain .online-badge');
  assert.doesNotMatch(htmlOnline, />\s*在线\s*</, 'Device card header must NOT display "在线" badge text');
  assert.match(htmlOnline, /class="[^"]*btn-view-health[^"]*"/, 'Device card must retain .btn-view-health');
  assert.match(htmlOnline, /class="[^"]*status-badge[^"]*"/, 'Device card must retain .status-badge');

  // Case 2: Disconnected device
  const offlineDev = {
    id: 'dev-offline-2',
    hostname: 'server.local',
    connected: false,
    sync_status: 'pending',
    health: { status: 'offline', reasons: [{ summary: 'Agent 活跃度心跳丢失' }] }
  };
  const htmlOffline = createDeviceCardHTML(offlineDev);
  assert.doesNotMatch(htmlOffline, /online-badge/i, 'Device card must NOT contain .online-badge');
  assert.doesNotMatch(htmlOffline, />\s*离线\s*<\/span>/, 'Device card header must NOT display "离线" connectivity badge');
  // Health OFFLINE badge should still be rendered as health status
  assert.match(htmlOffline, /health-offline/, 'Health OFFLINE status must continue to be rendered');
  assert.match(htmlOffline, />\s*离线\s*<\/button>/, 'Health status Chinese label must be rendered in health badge');
  assert.match(htmlOffline, /title="[^"]*OFFLINE/, 'Health badge title must retain OFFLINE code');
});

test('renderDevices filters by health state and normalizes retired sync or invalid filters to all', async () => {
  const { renderDevices } = await import('../static/js/devices/render.js');
  const { state } = await import('../static/js/state.js');

  function makePill(filter, active = false) {
    const classes = new Set(active ? ['active'] : []);
    return {
      dataset: { filter },
      classList: {
        add(...names) { names.forEach(n => classes.add(n)); },
        remove(...names) { names.forEach(n => classes.delete(n)); },
        contains(n) { return classes.has(n); },
        has(n) { return classes.has(n); }
      }
    };
  }

  const pillNodes = [
    makePill('all', true),
    makePill('healthy', false),
    makePill('degraded', false),
    makePill('offline', false)
  ];

  const container = element();
  const searchInput = element({ value: '' });

  globalThis.document = {
    getElementById(id) {
      if (id === 'deviceContainer') return container;
      if (id === 'deviceSearchInput') return searchInput;
      return null;
    },
    querySelectorAll(selector) {
      if (selector && selector.includes('filter-pill')) {
        return pillNodes;
      }
      return [];
    }
  };

  state.devices = [
    { id: 'd1', hostname: 'host-1', connected: true, health: { status: 'healthy' } },
    { id: 'd2', hostname: 'host-2', connected: false, health: { status: 'degraded' } },
    { id: 'd3', hostname: 'host-3', connected: false, health: { status: 'offline' } },
    { id: 'd4', hostname: 'host-4', connected: true, health: { status: 'unknown' } },
    { id: 'd5', hostname: 'host-5', connected: true }
  ];

  // Test legacy 'online' filter normalization
  state.currentFilter = 'online';
  pillNodes[0].classList.remove('active');
  pillNodes[1].classList.add('active');

  renderDevices();

  assert.equal(state.currentFilter, 'all', 'state.currentFilter must be normalized to "all"');
  assert.equal(pillNodes[0].classList.contains('active'), true, '"all" pill must have active class');
  assert.equal(pillNodes[1].classList.contains('active'), false, 'non-all pill must not have active class');
  assert.match(container.innerHTML, /host-1/);
  assert.match(container.innerHTML, /host-2/);

  state.currentFilter = 'healthy';
  renderDevices();
  assert.match(container.innerHTML, /host-1/);
  assert.doesNotMatch(container.innerHTML, /host-[2-5]/);

  state.currentFilter = 'degraded';
  renderDevices();
  assert.match(container.innerHTML, /host-2/);
  assert.doesNotMatch(container.innerHTML, /host-[1,3-5]/);

  state.currentFilter = 'offline';
  renderDevices();
  assert.equal(state.currentFilter, 'offline');
  assert.match(container.innerHTML, /host-3/);
  assert.doesNotMatch(container.innerHTML, /host-[1-2,4-5]/);

  // Retired sync filters must not leave the UI in an unreachable state.
  state.currentFilter = 'synced';
  renderDevices();
  assert.equal(state.currentFilter, 'all');
  assert.match(container.innerHTML, /host-[1-5]/);

  state.currentFilter = 'pending';
  renderDevices();
  assert.equal(state.currentFilter, 'all');

  // Test arbitrary invalid filter normalization
  state.currentFilter = 'unknown_filter_xxx';
  renderDevices();
  assert.equal(state.currentFilter, 'all');
});

test('isDeviceOnline evaluates connected property and falls back to updated_at when missing', async () => {
  const { isDeviceOnline } = await import('../static/js/devices/render.js');

  // Explicit connected
  assert.equal(isDeviceOnline({ connected: true }), true);
  assert.equal(isDeviceOnline({ connected: false }), false);

  // Fallback to updated_at (within 90s is online)
  const recent = new Date(Date.now() - 30 * 1000).toISOString();
  const stale = new Date(Date.now() - 180 * 1000).toISOString();

  assert.equal(isDeviceOnline({ updated_at: recent }), true);
  assert.equal(isDeviceOnline({ updated_at: stale }), false);
  assert.equal(isDeviceOnline({}), false);
});

test('createDeviceCardHTML renders explicit Administrator and non-default SSH ports accurately', async () => {
  const { createDeviceCardHTML } = await import('../static/js/devices/render.js');

  const winDev = {
    id: 'win-pc-1',
    hostname: 'win-pc',
    alias: 'Windows 工作站',
    os: 'windows',
    arch: 'amd64',
    mac: 'aa:bb:cc:dd:ee:ff',
    ssh_user: 'Administrator',
    ssh_port: 22,
    addresses: ['192.168.1.100'],
    connected: true,
    sync_status: 'synced',
    health: { status: 'healthy', reasons: [] }
  };

  const html = createDeviceCardHTML(winDev);
  assert.match(html, /ssh Administrator@192\.168\.1\.100/, 'Must render ssh Administrator@192.168.1.100 for port 22');
  assert.doesNotMatch(html, /ROKILAI\$/, 'Must NOT render machine account');

  const winCustomPort = {
    ...winDev,
    ssh_port: 2222
  };
  const htmlCustom = createDeviceCardHTML(winCustomPort);
  assert.match(htmlCustom, /ssh -p 2222 Administrator@192\.168\.1\.100/, 'Must render ssh -p 2222 Administrator@192.168.1.100 for custom port');
});

test('renderDeviceDetailView preserves active input value and focus during polling refresh in network section', async () => {
  const { renderDeviceDetailView } = await import('../static/js/devices/render.js');
  const { state } = await import('../static/js/state.js');

  const dev = {
    id: 'macbook-pro-8-local-0e93c101',
    hostname: 'MacBook-Pro-8.local',
    alias: 'MacBook Pro',
    os: 'darwin',
    arch: 'amd64',
    mac: 'ae:a0:c7:24:3e:5e',
    health: { status: 'healthy', reasons: [], metrics: { cpu_usage: 12, mem_usage: 45 } }
  };
  state.devices = [dev];

  let inputElement = null;
  let _innerHTML = '';
  const container = {
    id: 'deviceDetailContainer',
    tagName: 'DIV',
    get innerHTML() { return _innerHTML; },
    set innerHTML(val) {
      _innerHTML = val;
      // In a real browser, assigning innerHTML replaces children with fresh default nodes
      inputElement = {
        id: 'deviceDomainBindingInput',
        tagName: 'INPUT',
        value: '',
        selectionStart: 0,
        selectionEnd: 0,
        _focused: false,
        focus() { this._focused = true; },
        setSelectionRange(s, e) { this.selectionStart = s; this.selectionEnd = e; }
      };
    },
    contains(child) {
      return child === inputElement;
    },
    querySelectorAll(sel) {
      if (sel === 'input, textarea' && inputElement) return [inputElement];
      return [];
    }
  };

  const titleEl = { innerText: '' };
  const badgeEl = { innerHTML: '' };

  globalThis.document = {
    getElementById(id) {
      if (id === 'deviceDetailContainer') return container;
      if (id === 'deviceDetailTitle') return titleEl;
      if (id === 'deviceDetailBadge') return badgeEl;
      if (id === 'deviceDomainBindingInput') return inputElement;
      if (id === 'deviceDomainBindings') return { dataset: {} };
      return null;
    },
    querySelectorAll() { return []; },
    activeElement: null
  };

  // 1. Initial render of network section
  renderDeviceDetailView(dev.id, 'network');
  assert.match(container.innerHTML, /deviceDomainBindingInput/);

  // User types into the input and focuses it
  inputElement.value = 'mbp.rokilai.online';
  inputElement.selectionStart = 8;
  inputElement.selectionEnd = 8;
  inputElement._focused = true;
  globalThis.document.activeElement = inputElement;

  // 2. Trigger periodic polling refresh while user is typing
  renderDeviceDetailView(dev.id, 'network', { isPolling: true });

  // Assert: input value must NOT be wiped out
  assert.equal(inputElement.value, 'mbp.rokilai.online', 'Input value must be preserved during polling');
  assert.equal(inputElement._focused, true, 'Input focus must be preserved during polling');
  assert.equal(inputElement.selectionStart, 8, 'Cursor position must be preserved');
});

test('unchanged device display retains DOM; filters, operations and relative time still refresh', async () => {
  const { state } = await import('../static/js/state.js');
  const { renderDevices } = await import('../static/js/devices/render.js');
  const savedState = { ...state };
  const originalDocument = globalThis.document;
  const originalNow = Date.now;
  let writes = 0, html = '', clock = Date.parse('2026-01-01T12:00:00Z');
  const relativeNode = { dataset: { syncUpdatedAt: '2026-01-01T11:58:00Z' }, textContent: '2 分钟前' };
  const container = {
    firstChild: null,
    querySelectorAll(sel) {
      return sel === '.device-last-sync[data-sync-updated-at]' ? [relativeNode] : [];
    }
  };
  Object.defineProperty(container, 'innerHTML', {
    get() { return html; },
    set(value) { writes++; html = value; container.firstChild = { generation: writes }; }
  });
  const search = { value: '' };
  globalThis.document = {
    getElementById(id) { return id === 'deviceContainer' ? container : id === 'deviceSearchInput' ? search : null; },
    querySelectorAll() { return []; }
  };
  Date.now = () => clock;
  try {
    state.currentFilter = 'all'; state.openDropdownDevID = null;
    state.wakingDevices = new Set(); state.upgradingDevices = new Set(); state.shuttingDownDevices = new Set();
    state.devices = [{ id: 'stable', hostname: 'Stable', os: 'linux', connected: true, addresses: ['192.0.2.1'], sync_updated_at: '2026-01-01T11:58:00Z', health: { status: 'healthy' } }];
    renderDevices(); assert.equal(writes, 1);
    const first = container.firstChild;
    state.devices = JSON.parse(JSON.stringify(state.devices));
    renderDevices(); assert.equal(container.firstChild, first); assert.equal(writes, 1);
    // A menu opened by its own event handler must survive a subsequent poll.
    state.openDropdownDevID = 'stable';
    renderDevices(); assert.equal(container.firstChild, first);
    state.devices[0].last_seen_at = '2026-01-01T12:00:00Z';
    renderDevices(); assert.equal(writes, 1, 'non-displayed heartbeat should not rebuild cards');
    state.devices[0].alias = 'Renamed';
    renderDevices(); assert.equal(writes, 2); assert.match(html, /Renamed/); assert.match(html, /device-dropdown-menu is-open/);
    state.wakingDevices.add('stable'); renderDevices(); assert.equal(writes, 3);
    state.wakingDevices.delete('stable'); renderDevices(); assert.equal(writes, 4);
    clock += 60000; renderDevices(); assert.equal(writes, 4, 'relative time tick must update in place without rebuilding DOM'); assert.equal(relativeNode.textContent, '3 分钟前');
    search.value = 'absent'; renderDevices(); assert.equal(writes, 5); assert.match(html, /没有找到匹配/);
    renderDevices(); assert.equal(writes, 5, 'empty display should also be stable');
    search.value = ''; state.currentFilter = 'offline'; renderDevices(); assert.equal(writes, 5);
    state.currentFilter = 'healthy'; renderDevices(); assert.equal(writes, 6);
    // External DOM replacement invalidates the cached rendered tree.
    container.innerHTML = 'loading'; renderDevices(); assert.equal(writes, 8); assert.match(html, /Renamed/);
    state.devices = []; renderDevices(); assert.equal(writes, 9);
  } finally {
    Object.assign(state, savedState); globalThis.document = originalDocument; Date.now = originalNow;
  }
});

test('device detail buttons keep hostnames out of inline onclick JS strings', async () => {
  const { renderDeviceDetailView } = await import('../static/js/devices/render.js');
  const { state } = await import('../static/js/state.js');
  const savedState = { ...state };
  const originalDocument = globalThis.document;
  const container = element({ id: 'deviceDetailContainer' });
  const title = element({ id: 'deviceDetailTitle' });
  const badge = element({ id: 'deviceDetailBadge' });
  globalThis.document = {
    getElementById(id) {
      if (id === 'deviceDetailContainer') return container;
      if (id === 'deviceDetailTitle') return title;
      if (id === 'deviceDetailBadge') return badge;
      return null;
    },
    querySelectorAll() { return []; }
  };
  try {
    const dev = {
      id: "dev_'1",
      hostname: "a');alert(1);//",
      os: 'linux',
      arch: 'amd64',
      ssh_user: 'root',
      ssh_port: 22,
      addresses: ['192.0.2.10']
    };
    state.devices = [dev];

    renderDeviceDetailView(dev.id, 'ssh', { resetInputs: true });
    assert.match(container.innerHTML, /data-device-hostname="a&#039;\);alert\(1\);\/\/"/);
    assert.match(container.innerHTML, /onclick="handleDetailSync\(this\.dataset\.deviceId, this\.dataset\.deviceHostname\)"/);
    assert.doesNotMatch(container.innerHTML, /onclick="[^"]*alert\(1\)/);

    renderDeviceDetailView(dev.id, 'settings', { resetInputs: true });
    assert.match(container.innerHTML, /归属账号<\/span>\s*<span[^>]*>系统默认<\/span>/);
    dev.owner_username = 'roki';
    dev.owner_user_id = 'usr_example';
    renderDeviceDetailView(dev.id, 'settings', { resetInputs: true });
    assert.match(container.innerHTML, /归属账号<\/span>\s*<span[^>]*>roki<\/span>/);
    assert.doesNotMatch(container.innerHTML, /usr_example/);
    assert.match(container.innerHTML, /onclick="handleDetailShutdown\(this\.dataset\.deviceId, this\.dataset\.deviceHostname\)"/);
    assert.match(container.innerHTML, /onclick="handleDetailRemove\(this\.dataset\.deviceId, this\.dataset\.deviceHostname\)"/);
    assert.doesNotMatch(container.innerHTML, /onclick="[^"]*alert\(1\)/);
  } finally {
    Object.assign(state, savedState);
    globalThis.document = originalDocument;
  }
});
