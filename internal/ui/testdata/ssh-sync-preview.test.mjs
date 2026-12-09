import assert from 'node:assert/strict';
import test from 'node:test';

globalThis.window = { location: { origin: 'http://homeagent.test' } };
globalThis.localStorage = { getItem() { return null; } };

const { state } = await import('../static/js/state.js');
const { renderSyncPreviewHTML, loadDeviceSyncPreview, closeDeviceSyncPreview } = await import('../static/js/devices/actions-sync-preview.js');

test('renderSyncPreviewHTML renders keys, fingerprints, invalid warning, and escapes HTML', () => {
  const html = renderSyncPreviewHTML({
    online: true,
    needs_sync: true,
    expected_hash: 'abcdef1234567890',
    applied_hash: '000000000000',
    keys: [
      { device_id: 'homeagent-admin', algorithm: 'ssh-ed25519', fingerprint: 'SHA256:adminfp', is_admin: true },
      { device_id: '<script>x</script>', algorithm: 'ssh-ed25519', fingerprint: 'SHA256:userfp', is_admin: false }
    ],
    invalid_keys: [
      { device_id: 'dev-bad', reason: 'private key material is not allowed' }
    ]
  }, 'dev-1', 'host-1');

  assert.match(html, /SSH 公钥同步预览（共 2 条）/);
  assert.match(html, /检测到待同步变更/);
  assert.match(html, /SHA256:adminfp/);
  assert.match(html, /发现 1 条异常公钥/);
  assert.match(html, /&lt;script&gt;x&lt;\/script&gt;/);
  assert.doesNotMatch(html, /<script>x<\/script>/);
});

test('loadDeviceSyncPreview ignores stale response after switching device context', async () => {
  const classSet = new Set(['hidden']);
  const panel = {
    dataset: { deviceId: 'dev-a' },
    innerHTML: '',
    classList: {
      add: (c) => classSet.add(c),
      remove: (c) => classSet.delete(c),
      contains: (c) => classSet.has(c)
    }
  };

  const origDoc = globalThis.document;
  const origFetch = globalThis.fetch;
  let resolveFetch;
  globalThis.document = {
    getElementById: (id) => (id === 'deviceSyncPreviewPanel' ? panel : null)
  };
  globalThis.fetch = () => new Promise((resolve) => { resolveFetch = resolve; });

  state.serverHost = '';
  state.currentPage = 'deviceDetail';
  state.currentDetailDeviceId = 'dev-a';
  state.currentDetailSection = 'ssh';

  try {
    const promise = loadDeviceSyncPreview('dev-a', 'host-a');
    assert.equal(panel.classList.contains('hidden'), false);
    assert.match(panel.innerHTML, /正在计算同步预览/);

    // Switch device before response arrives
    state.currentDetailDeviceId = 'dev-b';
    panel.dataset.deviceId = 'dev-b';
    panel.innerHTML = 'new-device-placeholder';

    resolveFetch({
      ok: true,
      status: 200,
      json: async () => ({
        online: true,
        needs_sync: false,
        keys: [{ device_id: 'dev-a', algorithm: 'ssh-ed25519', fingerprint: 'SHA256:stale' }]
      })
    });
    await promise;

    assert.equal(panel.innerHTML, 'new-device-placeholder');

    closeDeviceSyncPreview();
    assert.equal(panel.classList.contains('hidden'), true);
  } finally {
    globalThis.document = origDoc;
    globalThis.fetch = origFetch;
  }
});
