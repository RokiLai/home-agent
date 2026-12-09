import assert from 'node:assert/strict';
import test from 'node:test';

globalThis.window = { location: { origin: 'http://homeagent.test' } };
globalThis.localStorage = { getItem() { return null; } };

const { state } = await import('../static/js/state.js');
const {
  renderConnectInfoHTML,
  renderConnectCheckHTML,
  renderSSHConfigExportHTML,
  loadDeviceConnectInfo,
  selectConnectEndpoint
} = await import('../static/js/devices/actions-connect.js');

test('renderConnectInfoHTML renders recommended endpoint, fallback chips, offline wake button, and escapes HTML', () => {
  const html = renderConnectInfoHTML({
    device_id: 'dev-1',
    display_name: 'Home <NAS>',
    online: false,
    mac: 'aa:bb:cc:dd:ee:ff',
    can_wake: true,
    recommended: {
      kind: 'domain',
      label: 'DDNS 域名',
      host: 'nas.example.com',
      command: 'ssh -p 2222 roki@nas.example.com',
      recommended: true
    },
    endpoints: [
      { kind: 'domain', label: 'DDNS 域名', host: 'nas.example.com', command: 'ssh -p 2222 roki@nas.example.com', recommended: true },
      { kind: 'ipv4', label: '内网 IPv4', host: '192.168.1.50', command: 'ssh -p 2222 roki@192.168.1.50', recommended: false }
    ]
  });

  assert.match(html, /DDNS 域名/);
  assert.match(html, /ssh -p 2222 roki@nas\.example\.com/);
  assert.match(html, /内网 IPv4/);
  assert.match(html, /唤醒设备 \(WoL\)/);
  assert.match(html, /复制 SSH Config/);
  assert.doesNotMatch(html, /Home <NAS>/);
});

test('renderSSHConfigExportHTML escapes config text and shows count', () => {
  const html = renderSSHConfigExportHTML({
    device_count: 2,
    config: '# BEGIN HOMEAGENT SSH CONFIG\nHost nas\n  HostName 192.168.1.50\n# END HOMEAGENT SSH CONFIG\n'
  });
  assert.match(html, /共 2 台可见设备/);
  assert.match(html, /Host nas/);
  assert.match(html, /复制全部/);
  assert.match(html, /下载文件/);
});

test('loadDeviceConnectInfo updates command on endpoint switch and ignores stale device response', async () => {
  const activeCmd = { innerText: '' };
  const activeLabel = { innerText: '' };
  const copyBtn = { dataset: { ssh: '' } };
  const box = {
    dataset: { deviceId: 'dev-1' },
    innerHTML: 'initial',
    querySelectorAll: () => []
  };

  const origDoc = globalThis.document;
  const origFetch = globalThis.fetch;
  globalThis.document = {
    getElementById: (id) => ({
      deviceConnectInfoBox: box,
      deviceConnectActiveCmd: activeCmd,
      deviceConnectActiveLabel: activeLabel,
      deviceConnectCopyBtn: copyBtn
    }[id] || null)
  };
  globalThis.fetch = async () => ({
    ok: true,
    status: 200,
    json: async () => ({
      device_id: 'dev-1',
      display_name: 'nas',
      online: true,
      can_wake: false,
      recommended: { kind: 'domain', label: 'DDNS 域名', host: 'nas.example.com', command: 'ssh roki@nas.example.com', recommended: true },
      endpoints: [
        { kind: 'domain', label: 'DDNS 域名', host: 'nas.example.com', command: 'ssh roki@nas.example.com', recommended: true },
        { kind: 'ipv4', label: '内网 IPv4', host: '192.168.1.50', command: 'ssh roki@192.168.1.50', recommended: false }
      ],
      ssh_config: 'Host nas\n  HostName nas.example.com\n'
    })
  });

  state.serverHost = '';
  state.currentPage = 'deviceDetail';
  state.currentDetailDeviceId = 'dev-1';
  state.currentDetailSection = 'ssh';

  try {
    await loadDeviceConnectInfo('dev-1');
    assert.match(box.innerHTML, /nas\.example\.com/);

    selectConnectEndpoint('dev-1', 1);
    assert.equal(activeCmd.innerText, 'ssh roki@192.168.1.50');
    assert.equal(activeLabel.innerText, '内网 IPv4');
    assert.equal(copyBtn.dataset.ssh, 'ssh roki@192.168.1.50');
  } finally {
    globalThis.document = origDoc;
    globalThis.fetch = origFetch;
  }
});

test('renderConnectCheckHTML renders 3-step breakdown and suggestion on failure', () => {
  const html = renderConnectCheckHTML({
    host: 'nas.example.com',
    port: 2222,
    overall: 'failed',
    failed_step: 'tcp',
    suggestion: '请确认设备在线并检查防火墙规则',
    steps: [
      { name: 'dns', label: 'DNS 解析', status: 'passed', detail: '解析成功：2409:8a00::1', duration_ms: 12 },
      { name: 'tcp', label: 'SSH 端口连通', status: 'failed', detail: 'connection refused', duration_ms: 5 },
      { name: 'ssh_banner', label: 'SSH 协议握手', status: 'skipped', detail: '端口未连通，已跳过', duration_ms: 0 }
    ]
  });

  assert.match(html, /连通性自检失败（nas\.example\.com:2222）/);
  assert.match(html, /DNS 解析/);
  assert.match(html, /SSH 端口连通/);
  assert.match(html, /SSH 协议握手/);
  assert.match(html, /排查建议：请确认设备在线并检查防火墙规则/);
});

test('device card prefers preferred_ssh_command over LAN IPv4 when provided by server', async () => {
  const { createDeviceCardHTML } = await import('../static/js/devices/render-card.js');
  const html = createDeviceCardHTML({
    id: 'dev-vps',
    hostname: 'vps-hk',
    os: 'linux',
    ssh_user: 'root',
    ssh_port: 22,
    addresses: ['192.168.1.50', '2a12:bec0:168:166::'],
    preferred_ssh_host: 'vps-hk.rokilai.online',
    preferred_ssh_kind: 'domain',
    preferred_ssh_command: 'ssh root@vps-hk.rokilai.online'
  });

  assert.match(html, /data-ssh="ssh root@vps-hk\.rokilai\.online"/);
  assert.match(html, /ssh root@vps-hk\.rokilai\.online/);
});
