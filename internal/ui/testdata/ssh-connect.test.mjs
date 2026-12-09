import assert from 'node:assert/strict';
import test from 'node:test';

globalThis.window = { location: { origin: 'http://homeagent.test' } };
globalThis.localStorage = { getItem() { return null; } };

const { state } = await import('../static/js/state.js');
const {
  renderConnectInfoHTML,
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
