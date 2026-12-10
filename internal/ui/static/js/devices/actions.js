import { state } from '../state.js';
import { apiFetch } from '../api.js';
import { showToast, copyToClipboard, addLog } from '../utils.js';
import { updateStats, renderDevices, renderDeviceDetailView } from './render.js';
import { renderGitHubDeviceMatrix, fetchGitHubStatus, handleToggleGitHubSync } from '../github.js';
import { commandHeaders, resolveDeviceConfirmTarget } from './actions-shared.js';
import { openConfirmModal } from '../confirm-modal.js';
import { checkOnboardingNewDevices } from '../onboarding.js';
import { normalizeDetailSection } from '../router.js';

const pendingSSHPorts = new Set();
const pendingDDNSPolicies = new Set();
let sshPortGeneration = 0;
export function isSSHPortSaving(id) { return pendingSSHPorts.has(id); }
export function copySSHCommand(button) { copyToClipboard(button.dataset.ssh, 'SSH 命令已复制'); }

export async function saveSSHPort(deviceId, restore = false) {
 if (pendingSSHPorts.has(deviceId)) return;
 const device = state.devices.find(d => d.id === deviceId);
 if (!device || device.can_edit_ssh_port !== true) return;
 const input = document.getElementById('sshPortInput');
 const value = restore ? 0 : Number(input?.value);
 const feedback = document.getElementById('sshPortFeedback');
 if (!restore && (!input?.value.trim() || !Number.isInteger(value) || value < 1 || value > 65535)) {
  if (feedback) feedback.innerText = '请输入 1–65535 的整数端口';
  input?.setAttribute('aria-invalid', 'true'); return;
 }
 const current = () => state.currentPage === 'deviceDetail' && state.currentDetailDeviceId === deviceId && normalizeDetailSection(state.currentDetailSection) === 'network' && document.getElementById('sshPortInput') === input;
 pendingSSHPorts.add(deviceId); sshPortGeneration++;
 for (const id of ['sshPortSave', 'sshPortRestore']) { const el = document.getElementById(id); if (el) el.disabled = true; }
 if (feedback) feedback.innerText = '正在保存…';
 let updated;
 try {
  const res = await apiFetch(`${state.serverHost}/api/v1/devices/${encodeURIComponent(deviceId)}`, { method: 'PATCH', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ ssh_port_override: value }) });
  if (!res.ok) throw new Error(`HTTP ${res.status}`);
  const response = await res.json();
  if (response.id !== deviceId || !Number.isInteger(response.ssh_port) || response.ssh_port < 1 || response.ssh_port > 65535) throw new Error('设备响应不匹配');
  updated = response;
  const index = state.devices.findIndex(d => d.id === deviceId);
  if (index >= 0) state.devices[index] = updated;
 } catch (err) {
  if (current() && feedback) feedback.innerText = `保存失败：${err.message}`;
 } finally {
  pendingSSHPorts.delete(deviceId); sshPortGeneration++;
  if (current()) {
   if (updated) {
    renderDeviceDetailView(deviceId, 'network', { resetInputs: true });
    const message = document.getElementById('sshPortFeedback'); if (message) message.innerText = restore ? '已恢复客户端上报值' : '端口已保存';
   } else {
    const save = document.getElementById('sshPortSave'); if (save) save.disabled = false;
    const reset = document.getElementById('sshPortRestore'); if (reset) reset.disabled = !device.ssh_port_override;
   }
  }
  if (updated) renderDevices();
 }
}

export async function toggleDeviceDDNSIgnoreRouterPrefix(deviceId, checked) {
  if (pendingDDNSPolicies.has(deviceId)) return;
  const device = state.devices.find(d => d.id === deviceId);
  if (!device || device.can_edit_ssh_port === false) return;
  const checkbox = document.getElementById('deviceDDNSIgnoreRouterPrefix');
  const feedback = document.getElementById('deviceDDNSIgnoreRouterPrefixFeedback');
  const nextValue = Boolean(checked);
  const matchesView = () =>
    (state.currentPage !== 'deviceDetail' || (state.currentDetailDeviceId === deviceId && normalizeDetailSection(state.currentDetailSection) === 'network')) &&
    (!checkbox || document.getElementById('deviceDDNSIgnoreRouterPrefix') === checkbox);

  pendingDDNSPolicies.add(deviceId);
  sshPortGeneration++;
  if (checkbox) checkbox.disabled = true;
  if (feedback) feedback.innerText = '正在保存…';

  let updated = null;
  let errMsg = '';
  try {
    const res = await apiFetch(`${state.serverHost}/api/v1/devices/${encodeURIComponent(deviceId)}`, {
      method: 'PATCH',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ ddns_ignore_router_prefix: nextValue })
    });
    if (!res.ok) throw new Error(`HTTP ${res.status}`);
    const response = await res.json();
    if (response.id !== deviceId || Boolean(response.ddns_ignore_router_prefix) !== nextValue) {
      throw new Error('设备响应不匹配');
    }
    updated = response;
    const index = state.devices.findIndex(d => d.id === deviceId);
    if (index >= 0) state.devices[index] = updated;
  } catch (err) {
    errMsg = err?.message || '保存失败';
    showToast(`保存独立公网 IPv6 设置失败：${errMsg}`, 'error');
  } finally {
    pendingDDNSPolicies.delete(deviceId);
    sshPortGeneration++;
    const inNetwork = state.currentPage === 'deviceDetail' && state.currentDetailDeviceId === deviceId && normalizeDetailSection(state.currentDetailSection) === 'network';
    if (updated) {
      if (inNetwork && document.getElementById('deviceDetailContainer')) {
        renderDeviceDetailView(deviceId, 'network');
        const nextFeedback = document.getElementById('deviceDDNSIgnoreRouterPrefixFeedback');
        if (nextFeedback) nextFeedback.innerText = nextValue ? '已开启独立公网 IPv6' : '已恢复路由器前缀过滤';
      } else if (matchesView()) {
        if (checkbox) {
          checkbox.checked = nextValue;
          checkbox.disabled = false;
        }
        if (feedback) feedback.innerText = nextValue ? '已开启独立公网 IPv6' : '已恢复路由器前缀过滤';
      }
      if (document.getElementById('deviceContainer')) renderDevices();
    } else if (matchesView()) {
      if (checkbox) {
        checkbox.checked = !nextValue;
        checkbox.disabled = false;
      }
      if (feedback) feedback.innerText = `保存失败：${errMsg}`;
    }
  }
}

export async function fetchDevices() {
  if (state.isFetching || pendingSSHPorts.size > 0 || pendingDDNSPolicies.size > 0) return;
  const portGeneration = sshPortGeneration;
  state.isFetching = true;

  const liveStatusText = document.getElementById('liveStatusText');
  const liveIndicator = typeof document.querySelector === 'function' ? document.querySelector('.live-status-indicator') : null;

  try {
    const res = await apiFetch(`${state.serverHost}/api/v1/devices`);
    if (!res.ok) {
      if (liveStatusText) liveStatusText.innerText = `异常 (${res.status})`;
      if (liveIndicator) {
        liveIndicator.title = `异常 (${res.status})`;
        liveIndicator.classList?.add('is-error');
      }
      return;
    }

    if (liveStatusText) liveStatusText.innerText = '实时连接中';
    if (liveIndicator) {
      liveIndicator.title = '实时连接中';
      liveIndicator.classList?.remove('is-error');
    }
    const data = await res.json();
    if (portGeneration !== sshPortGeneration) return;
    state.devices = data.devices || [];
    state.serverHash = data.server_hash || '';
    state.devicesLoaded = true;
  } catch (err) {
    if (err.message !== 'Unauthorized') {
      if (liveStatusText) liveStatusText.innerText = '无法连接服务';
      if (liveIndicator) {
        liveIndicator.title = '无法连接服务';
        liveIndicator.classList?.add('is-error');
      }
      console.error('Fetch devices network error:', err);
    }
    return;
  } finally {
    state.isFetching = false;
  }

  try {
    updateStats();
    renderDevices();
    checkOnboardingNewDevices();
    if (state.currentPage === 'deviceDetail' && state.currentDetailDeviceId) {
      const curDev = (state.devices || []).find(d => d.id === state.currentDetailDeviceId);
      const curFingerprint = curDev ? JSON.stringify([
        curDev.id,
        curDev.hostname,
        curDev.alias,
        curDev.arch,
        curDev.os,
        curDev.mac,
        curDev.agent_version,
        curDev.addresses,
        curDev.ssh_user,
        curDev.ssh_port,
        curDev.ssh_port_reported,
        curDev.ssh_port_override,
        curDev.can_edit_ssh_port,
        curDev.sync_status,
        curDev.applied_hash,
        curDev.sync_updated_at,
        curDev.github_sync_enabled,
        curDev.github_status,
        curDev.ddns_domain,
        curDev.ddns_ignore_router_prefix,
        curDev.health,
        state.currentDetailSection
      ]) : '';
      if (curFingerprint !== state.lastDetailFingerprint) {
        const rendered = renderDeviceDetailView(state.currentDetailDeviceId, state.currentDetailSection, { isPolling: true });
        if (rendered !== false) {
          state.lastDetailFingerprint = curFingerprint;
        }
      }
    }
    renderGitHubDeviceMatrix((id, checked) => handleToggleGitHubSync(id, checked, () => {
      fetchDevices();
      fetchGitHubStatus();
    }));
  } catch (err) {
    console.error('Render devices error:', err);
  }
}

export async function handleSyncAll() {
  const btnSyncAll = document.getElementById('btnSyncAll');
  const syncAllIcon = document.getElementById('syncAllIcon');
  const syncAllBtnText = document.getElementById('syncAllBtnText');

  const deviceCount = Array.isArray(state.devices) ? state.devices.length : 0;
  const confirmed = await openConfirmModal({
    title: '确认执行全网同步',
    message: `将向当前 ${deviceCount} 台受管设备下发最新配置与 SSH 公钥同步指令。`,
    detail: '在线设备会立即应用配置变更，离线设备将保持等待状态。',
    confirmText: '立即全网同步',
    tone: 'primary',
    triggerEl: btnSyncAll
  });
  if (!confirmed) return;

  if (btnSyncAll) btnSyncAll.disabled = true;
  if (syncAllIcon) syncAllIcon.classList.add('spinning');
  if (syncAllBtnText) syncAllBtnText.innerText = '正在同步...';
  addLog('info', '开始触发全网设备配置下发与公钥同步...');

  try {
    const res = await apiFetch(`${state.serverHost}/api/v1/sync`, {
      method: 'POST',
      headers: commandHeaders()
    });

    if (!res.ok) {
      throw new Error(`HTTP ${res.status}`);
    }

    const data = await res.json();
    const versionText = data.version
      ? `版本: ${data.version}`
      : `已下发 ${Array.isArray(data.commands) ? data.commands.length : (Array.isArray(data.results) ? data.results.length : 0)} 台设备`;
    showToast(`全网同步触发成功 (${versionText})`, 'success');
    addLog('success', data.version ? `全网同步成功下发至各设备，最新版本号: ${data.version}` : `全网同步已下发至设备 (${versionText})`);
    await fetchDevices();
  } catch (err) {
    console.error('Failed to trigger sync all:', err);
    showToast(`全网同步失败: ${err.message}`, 'error');
    addLog('warn', `全网同步失败: ${err.message}`);
  } finally {
    if (btnSyncAll) btnSyncAll.disabled = false;
    if (syncAllIcon) syncAllIcon.classList.remove('spinning');
    if (syncAllBtnText) syncAllBtnText.innerText = '全网同步';
  }
}


export async function shutdownDevice(button) {
  const devID = button.dataset.id;
  const hostname = button.dataset.hostname || devID;
  const alias = button.dataset.alias;
  const { displayName, confirmTarget } = resolveDeviceConfirmTarget(devID, hostname, alias);

  const confirmed = await openConfirmModal({
    title: '确认远程关闭设备',
    message: `即将向设备「${displayName}」下发远程关机指令。`,
    detail: '关机后无法通过网络连接该设备，仅支持在同一局域网内通过 WOL 唤醒或物理开机。',
    confirmText: '确认远程关机',
    tone: 'warning',
    requireText: confirmTarget,
    triggerEl: button
  });
  if (!confirmed) {
    return;
  }

  button.disabled = true;
  state.shuttingDownDevices.add(devID);
  button.classList.add('is-shutting-down');
  addLog('warn', `正在向设备 [${displayName}] 发送关机指令...`);

  try {
    const res = await apiFetch(`${state.serverHost}/api/v1/devices/${encodeURIComponent(devID)}/shutdown`, {
      method: 'POST',
      headers: commandHeaders(),
      body: JSON.stringify({ reason: 'web_ui_request', delay_seconds: 1 })
    });

    if (!res.ok) {
      const errText = await res.text();
      throw new Error(errText || `HTTP ${res.status}`);
    }

    showToast(`已向 ${displayName} 下发关机指令`, 'warn');
    addLog('warn', `远程关机指令已成功派发至设备 [${displayName}]`);
  } catch (err) {
    console.error('Failed to shutdown device:', err);
    showToast(`关机请求失败: ${err.message}`, 'error');
    addLog('error', `关机设备 [${displayName}] 失败: ${err.message}`);
  } finally {
    setTimeout(() => {
      state.shuttingDownDevices.delete(devID);
      renderDevices();
    }, 5000);
  }
}

export async function wakeDevice(button) {
  const devID = button.dataset.id;
  const hostname = button.dataset.hostname || devID;
  const mac = button.dataset.mac;

  if (!mac) {
    showToast(`设备 ${hostname} 尚未上报物理 MAC 地址，无法发送唤醒包`, 'warn');
    addLog('warn', `唤醒失败: 设备 ${hostname} 缺少 MAC 地址`);
    return;
  }

  button.disabled = true;
  state.wakingDevices.add(devID);
  button.classList.add('is-waking');
  const span = button.querySelector('span:last-child');
  if (span) span.innerText = '唤醒中';
  addLog('info', `向设备 [${hostname}] (${mac}) 发送 Wake on LAN 唤醒包...`);

  try {
    const res = await apiFetch(`${state.serverHost}/api/v1/devices/${encodeURIComponent(devID)}/wake`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' }
    });

    if (!res.ok) {
      const errText = await res.text();
      throw new Error(errText || `HTTP ${res.status}`);
    }

    showToast(`已向 ${hostname} 发送 WOL 魔术包`, 'success');
    addLog('success', `WOL 唤醒包已成功广播至 [${hostname}] (${mac})`);
  } catch (err) {
    console.error('Failed to wake device:', err);
    showToast(`唤醒请求失败: ${err.message}`, 'error');
    addLog('warn', `唤醒设备 [${hostname}] 失败: ${err.message}`);
  } finally {
    setTimeout(() => {
      state.wakingDevices.delete(devID);
      renderDevices();
    }, 4000);
  }
}


export async function syncDevice(button) {
  const id = button.dataset.id;
  const hostname = button.dataset.hostname || id;

  button.disabled = true;
  addLog('info', `向设备 [${hostname}] 触发密钥同步...`);

  try {
    const res = await apiFetch(`${state.serverHost}/api/v1/devices/${encodeURIComponent(id)}/sync`, {
      method: 'POST',
      headers: commandHeaders()
    });

    if (!res.ok) {
      throw new Error(`HTTP ${res.status}`);
    }

    showToast(`设备 ${hostname} 密钥同步已触发`, 'success');
    addLog('success', `设备 [${hostname}] 同步指令下发成功`);
    await fetchDevices();
  } catch (err) {
    console.error('Failed to sync device:', err);
    showToast(`设备同步失败: ${err.message}`, 'error');
    addLog('warn', `设备 [${hostname}] 同步失败: ${err.message}`);
  } finally {
    button.disabled = false;
  }
}

export async function deleteDevice(id, hostname, alias = '', triggerEl = null) {
  const { displayName, confirmTarget } = resolveDeviceConfirmTarget(id, hostname, alias);
  const confirmed = await openConfirmModal({
    title: '确认移除此设备',
    message: `确定要从控制平面永久移除设备「${displayName}」吗？`,
    detail: '该操作不可逆。移除后设备凭据立即失效，如需重新接入必须再次运行安装命令。',
    confirmText: '永久移除设备',
    tone: 'danger',
    requireText: confirmTarget,
    triggerEl
  });
  if (!confirmed) {
    return;
  }

  addLog('info', `正在移除设备 [${displayName}]...`);
  try {
    const res = await apiFetch(`${state.serverHost}/api/v1/devices/${encodeURIComponent(id)}`, {
      method: 'DELETE',
      headers: commandHeaders()
    });

    if (!res.ok) {
      throw new Error(`HTTP ${res.status}`);
    }

    showToast(`设备 "${displayName}" 已成功移除`, 'success');
    addLog('success', `设备 [${displayName}] 已从注册表中移除`);
    await fetchDevices();
  } catch (err) {
    console.error('Failed to delete device:', err);
    showToast(`移除设备失败: ${err.message}`, 'error');
    addLog('warn', `移除设备 [${displayName}] 失败: ${err.message}`);
  }
}


export * from './actions-upgrade.js';
export * from './actions-health.js';
export * from './actions-grants.js';
export * from './actions-domain-bindings.js';
export * from './actions-card-events.js';
export * from './actions-sync-preview.js';
export * from './actions-connect.js';

import { openDeviceShareModal, closeDeviceShareModal, handlePutGrantSubmit, handleRevokeGrant, openDeviceTransferModal, closeDeviceTransferModal, handleTransferSubmit, loadDeviceDetailGrants } from './actions-grants.js';
import { handleDetailShutdown, handleDetailRemove, handleDetailSync } from './actions-card-events.js';
import { loadDeviceSyncPreview, closeDeviceSyncPreview } from './actions-sync-preview.js';
import { loadDeviceConnectInfo, selectConnectEndpoint, copyDeviceSSHConfig, runDeviceConnectCheck, openSSHConfigExport, closeSSHConfigExport, copyExportedSSHConfig, downloadExportedSSHConfig } from './actions-connect.js';

if (typeof window !== 'undefined') {
  window.openDeviceShareModal = openDeviceShareModal;
  window.closeDeviceShareModal = closeDeviceShareModal;
  window.handlePutGrantSubmit = handlePutGrantSubmit;
  window.handleRevokeGrant = handleRevokeGrant;
  window.openDeviceTransferModal = openDeviceTransferModal;
  window.closeDeviceTransferModal = closeDeviceTransferModal;
  window.handleTransferSubmit = handleTransferSubmit;
  window.handleDetailShutdown = handleDetailShutdown;
  window.handleDetailRemove = handleDetailRemove;
  window.handleDetailSync = handleDetailSync;
  window.loadDeviceSyncPreview = loadDeviceSyncPreview;
  window.closeDeviceSyncPreview = closeDeviceSyncPreview;
  window.loadDeviceConnectInfo = loadDeviceConnectInfo;
  window.selectConnectEndpoint = selectConnectEndpoint;
  window.copyDeviceSSHConfig = copyDeviceSSHConfig;
  window.runDeviceConnectCheck = runDeviceConnectCheck;
  window.openSSHConfigExport = openSSHConfigExport;
  window.closeSSHConfigExport = closeSSHConfigExport;
  window.copyExportedSSHConfig = copyExportedSSHConfig;
  window.downloadExportedSSHConfig = downloadExportedSSHConfig;
  window.wakeDevice = wakeDevice;
  window.saveSSHPort = saveSSHPort;
  window.toggleDeviceDDNSIgnoreRouterPrefix = toggleDeviceDDNSIgnoreRouterPrefix;
  window.copySSHCommand = copySSHCommand;
  window.loadDeviceDetailGrants = loadDeviceDetailGrants;
}
