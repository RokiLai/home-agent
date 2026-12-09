import { state } from '../state.js';
import { apiFetch } from '../api.js';
import { escapeHTML } from '../utils.js';

let syncPreviewSeq = 0;

export function renderSyncPreviewHTML(data, deviceId, hostname = '') {
  const keys = Array.isArray(data?.keys) ? data.keys : [];
  const invalidKeys = Array.isArray(data?.invalid_keys) ? data.invalid_keys : [];
  const needsSync = Boolean(data?.needs_sync);
  const online = Boolean(data?.online);
  const expectedHash = data?.expected_hash ? String(data.expected_hash).slice(0, 12) : '-';
  const appliedHash = data?.applied_hash ? String(data.applied_hash).slice(0, 12) : '未上报';

  const statusText = needsSync
    ? '检测到待同步变更（期望公钥集与设备已应用摘要不一致）'
    : '当前公钥集已收敛，无需额外写入';
  const onlineText = online ? '设备当前在线（可通过 SSE 实时下发）' : '设备当前离线（立即同步可能等待重连或失败）';

  const invalidBlock = invalidKeys.length > 0 ? `
    <div class="alert-box mt-2" style="border-left: 3px solid var(--rose); padding: 8px 10px; background: rgba(244,63,94,0.08);">
      <div style="font-weight: 600; color: var(--rose);">发现 ${invalidKeys.length} 条异常公钥（不会写入设备）</div>
      ${invalidKeys.map(item => `
        <div class="font-sm text-muted">${escapeHTML(item.device_id || '未知来源')}：${escapeHTML(item.reason || '校验失败')}</div>
      `).join('')}
    </div>
  ` : '';

  const keyListHTML = keys.length > 0 ? `
    <div class="sync-preview-keys mt-2" style="display:flex; flex-direction:column; gap:6px;">
      ${keys.map(k => `
        <div class="sync-preview-key-row" style="display:flex; justify-content:space-between; align-items:center; gap:8px; padding:6px 8px; border:1px solid var(--border-color); border-radius:6px; flex-wrap:wrap;">
          <div>
            <strong>${escapeHTML(k.device_id || 'unknown')}</strong>
            ${k.is_admin ? '<span class="badge badge-secondary font-sm" style="margin-left:6px;">管理员</span>' : ''}
            <span class="text-muted font-sm" style="margin-left:6px;">${escapeHTML(k.algorithm || '')}</span>
          </div>
          <code class="font-mono font-sm text-muted">${escapeHTML(k.fingerprint || '')}</code>
        </div>
      `).join('')}
    </div>
  ` : '<p class="text-muted font-sm mt-2">当前无待写入的托管公钥（将清空 HomeAgent 托管区，不影响用户自有密钥）。</p>';

  return `
    <div class="sync-preview-box" style="margin-top:12px; padding:12px; border:1px solid var(--border-color); border-radius:8px; background:var(--bg-subtle, rgba(148,163,184,0.06));">
      <div style="display:flex; justify-content:space-between; align-items:center; gap:8px; flex-wrap:wrap;">
        <strong>SSH 公钥同步预览（共 ${keys.length} 条）</strong>
        <button class="btn btn-secondary btn-xs" onclick="closeDeviceSyncPreview()">收起预览</button>
      </div>
      <div class="font-sm mt-2">
        <div>${escapeHTML(statusText)}</div>
        <div class="text-muted">${escapeHTML(onlineText)} · 期望摘要 <code>${escapeHTML(expectedHash)}</code> / 已应用 <code>${escapeHTML(appliedHash)}</code></div>
      </div>
      ${invalidBlock}
      ${keyListHTML}
      <div class="mt-3" style="display:flex; justify-content:flex-end; gap:8px;">
        <button class="btn btn-secondary btn-sm" onclick="closeDeviceSyncPreview()">取消</button>
        <button class="btn btn-primary btn-sm" data-device-id="${escapeHTML(deviceId)}" data-device-hostname="${escapeHTML(hostname)}" onclick="handleDetailSync(this.dataset.deviceId, this.dataset.deviceHostname)">确认并立即同步</button>
      </div>
    </div>
  `;
}

export function closeDeviceSyncPreview() {
  syncPreviewSeq++;
  const panel = document.getElementById('deviceSyncPreviewPanel');
  if (!panel) return;
  panel.classList.add('hidden');
  panel.innerHTML = '';
}

export async function loadDeviceSyncPreview(deviceId, hostname = '') {
  const panel = document.getElementById('deviceSyncPreviewPanel');
  if (!panel || !deviceId) return;

  const seq = ++syncPreviewSeq;
  panel.classList.remove('hidden');
  panel.innerHTML = '<div class="text-muted font-sm mt-2">正在计算同步预览…</div>';

  const isCurrentPanel = () => {
    if (seq !== syncPreviewSeq) return false;
    const current = document.getElementById('deviceSyncPreviewPanel');
    if (!current || current.dataset?.deviceId !== deviceId) return false;
    if (state.currentPage === 'deviceDetail' && (state.currentDetailDeviceId !== deviceId || state.currentDetailSection !== 'ssh')) {
      return false;
    }
    return true;
  };

  try {
    const res = await apiFetch(`${state.serverHost}/api/v1/devices/${encodeURIComponent(deviceId)}/sync-preview`);
    if (!res.ok) {
      throw new Error(`HTTP ${res.status}`);
    }
    const data = await res.json();
    if (!isCurrentPanel()) return;
    panel.innerHTML = renderSyncPreviewHTML(data, deviceId, hostname);
  } catch (err) {
    if (!isCurrentPanel()) return;
    panel.innerHTML = `
      <div class="sync-preview-box mt-2" style="padding:10px; border:1px solid var(--rose); border-radius:8px;">
        <span style="color: var(--rose);">加载同步预览失败：${escapeHTML(err?.message || '未知错误')}</span>
      </div>
    `;
  }
}
