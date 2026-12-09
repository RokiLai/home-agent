import { state } from '../state.js';
import { apiFetch } from '../api.js';
import { escapeHTML, copyToClipboard, showToast } from '../utils.js';

let connectInfoSeq = 0;
let sshConfigExportSeq = 0;
const connectInfoCache = new Map();
let lastExportedSSHConfig = '';

export function renderConnectInfoHTML(info) {
  const endpoints = Array.isArray(info?.endpoints) ? info.endpoints : [];
  const recommended = info?.recommended || endpoints[0] || null;
  if (!recommended) {
    return '<div class="text-muted font-sm">暂无可用的 SSH 连接入口。</div>';
  }

  const deviceId = info.device_id || '';
  const hostname = info.display_name || deviceId;
  const chips = endpoints.map((ep, idx) => `
    <button
      type="button"
      class="btn btn-xs ${idx === 0 ? 'btn-primary' : 'btn-secondary'} connect-endpoint-chip"
      data-device-id="${escapeHTML(deviceId)}"
      data-index="${idx}"
      onclick="selectConnectEndpoint(this.dataset.deviceId, Number(this.dataset.index))"
      title="${escapeHTML(ep.host || '')}"
    >${escapeHTML(ep.label || ep.kind || '地址')}${ep.recommended ? ' · 推荐' : ''}</button>
  `).join('');

  const wakeBlock = (!info.online && info.can_wake) ? `
    <div class="mt-2" style="display:flex; align-items:center; justify-content:space-between; gap:8px; padding:8px 10px; border-radius:6px; border:1px solid var(--border-color); flex-wrap:wrap;">
      <span class="font-sm text-muted">设备当前离线（MAC: <code>${escapeHTML(info.mac || '')}</code>），可先唤醒再连接</span>
      <button type="button" class="btn btn-secondary btn-xs" data-id="${escapeHTML(deviceId)}" data-hostname="${escapeHTML(hostname)}" onclick="wakeDevice(this)">唤醒设备 (WoL)</button>
    </div>
  ` : '';

  return `
    <div class="connect-info-box">
      <div style="display:flex; align-items:center; justify-content:space-between; gap:8px; flex-wrap:wrap;">
        <span class="text-muted font-sm">推荐连接方式：<strong id="deviceConnectActiveLabel">${escapeHTML(recommended.label || recommended.kind || '')}</strong></span>
        <div style="display:flex; gap:6px; flex-wrap:wrap;">
          ${chips}
          <button type="button" class="btn btn-secondary btn-xs" data-device-id="${escapeHTML(deviceId)}" onclick="copyDeviceSSHConfig(this.dataset.deviceId)">复制 SSH Config</button>
        </div>
      </div>
      <div class="code-box mt-2" style="display:flex; justify-content:space-between; align-items:center; gap:8px;">
        <code id="deviceConnectActiveCmd" class="font-mono">${escapeHTML(recommended.command || '')}</code>
        <button id="deviceConnectCopyBtn" type="button" class="btn btn-copy" data-ssh="${escapeHTML(recommended.command || '')}" onclick="copySSHCommand(this)">复制</button>
      </div>
      ${wakeBlock}
    </div>
  `;
}

export function selectConnectEndpoint(deviceId, index) {
  const info = connectInfoCache.get(deviceId);
  if (!info || !Array.isArray(info.endpoints) || !info.endpoints[index]) return;
  const ep = info.endpoints[index];
  const cmdEl = document.getElementById('deviceConnectActiveCmd');
  const labelEl = document.getElementById('deviceConnectActiveLabel');
  const copyBtn = document.getElementById('deviceConnectCopyBtn');
  if (cmdEl) cmdEl.innerText = ep.command || '';
  if (labelEl) labelEl.innerText = ep.label || ep.kind || '';
  if (copyBtn) copyBtn.dataset.ssh = ep.command || '';

  const box = document.getElementById('deviceConnectInfoBox');
  if (box && typeof box.querySelectorAll === 'function') {
    box.querySelectorAll('.connect-endpoint-chip').forEach((btn, idx) => {
      if (btn.classList) {
        btn.classList.toggle('btn-primary', idx === index);
        btn.classList.toggle('btn-secondary', idx !== index);
      }
    });
  }
}

export function copyDeviceSSHConfig(deviceId) {
  const info = connectInfoCache.get(deviceId);
  if (!info?.ssh_config) {
    showToast('连接信息尚未加载完成', 'error');
    return;
  }
  copyToClipboard(info.ssh_config, '单设备 SSH Config 已复制');
}

export async function loadDeviceConnectInfo(deviceId) {
  const box = document.getElementById('deviceConnectInfoBox');
  if (!box || !deviceId) return;

  const seq = ++connectInfoSeq;
  const isCurrent = () => {
    if (seq !== connectInfoSeq) return false;
    const current = document.getElementById('deviceConnectInfoBox');
    if (!current || current.dataset?.deviceId !== deviceId) return false;
    if (state.currentPage === 'deviceDetail' && (state.currentDetailDeviceId !== deviceId || state.currentDetailSection !== 'ssh')) {
      return false;
    }
    return true;
  };

  try {
    const res = await apiFetch(`${state.serverHost}/api/v1/devices/${encodeURIComponent(deviceId)}/connect-info`);
    if (!res.ok) throw new Error(`HTTP ${res.status}`);
    const info = await res.json();
    if (!isCurrent()) return;
    connectInfoCache.set(deviceId, info);
    box.innerHTML = renderConnectInfoHTML(info);
  } catch (_) {
    // 保留基础 SSH 命令兜底，避免打断页面
  }
}

export function renderSSHConfigExportHTML(data) {
  const configText = data?.config || '';
  const count = Number(data?.device_count || 0);
  return `
    <div class="ssh-config-export-box" style="margin-bottom:16px; padding:12px; border:1px solid var(--border-color); border-radius:8px; background:var(--bg-subtle, rgba(148,163,184,0.06));">
      <div style="display:flex; justify-content:space-between; align-items:center; gap:8px; flex-wrap:wrap;">
        <strong>~/.ssh/config 导出预览（共 ${count} 台可见设备，含离线设备）</strong>
        <div style="display:flex; gap:6px; flex-wrap:wrap;">
          <button type="button" class="btn btn-primary btn-xs" onclick="copyExportedSSHConfig()">复制全部</button>
          <button type="button" class="btn btn-secondary btn-xs" onclick="downloadExportedSSHConfig()">下载文件</button>
          <button type="button" class="btn btn-secondary btn-xs" onclick="closeSSHConfigExport()">收起</button>
        </div>
      </div>
      <pre class="code-box font-mono font-sm mt-2" style="max-height:260px; overflow:auto; white-space:pre;">${escapeHTML(configText)}</pre>
      <p class="text-muted font-sm mt-1">不包含私钥路径或凭据；可直接追加至本机 <code>~/.ssh/config</code>。</p>
    </div>
  `;
}

export async function openSSHConfigExport() {
  const panel = document.getElementById('sshConfigExportPanel');
  if (!panel) return;
  const seq = ++sshConfigExportSeq;
  panel.classList.remove('hidden');
  panel.innerHTML = '<div class="text-muted font-sm mb-3">正在生成 ~/.ssh/config…</div>';
  try {
    const res = await apiFetch(`${state.serverHost}/api/v1/ssh-config`);
    if (!res.ok) throw new Error(`HTTP ${res.status}`);
    const data = await res.json();
    if (seq !== sshConfigExportSeq) return;
    lastExportedSSHConfig = data?.config || '';
    panel.innerHTML = renderSSHConfigExportHTML(data);
  } catch (err) {
    if (seq !== sshConfigExportSeq) return;
    panel.innerHTML = `<div class="mb-3" style="color:var(--rose);">导出 SSH Config 失败：${escapeHTML(err?.message || '未知错误')}</div>`;
  }
}

export function closeSSHConfigExport() {
  sshConfigExportSeq++;
  const panel = document.getElementById('sshConfigExportPanel');
  if (!panel) return;
  panel.classList.add('hidden');
  panel.innerHTML = '';
}

export function copyExportedSSHConfig() {
  if (!lastExportedSSHConfig) return;
  copyToClipboard(lastExportedSSHConfig, 'SSH Config 已复制到剪贴板');
}

export function downloadExportedSSHConfig() {
  if (!lastExportedSSHConfig || typeof Blob === 'undefined' || typeof URL === 'undefined') return;
  const blob = new Blob([lastExportedSSHConfig], { type: 'text/plain;charset=utf-8' });
  const url = URL.createObjectURL(blob);
  const a = document.createElement('a');
  a.href = url;
  a.download = 'homeagent_ssh_config';
  document.body.appendChild(a);
  a.click();
  document.body.removeChild(a);
  URL.revokeObjectURL(url);
}
