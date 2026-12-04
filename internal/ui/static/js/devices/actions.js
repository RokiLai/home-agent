import { state } from '../state.js';
import { apiFetch } from '../api.js';
import { showToast, copyToClipboard, addLog, filterAndClassifyIPs, escapeHTML } from '../utils.js';
import { updateStats, renderDashboardSummary, renderDevices, renderDeviceDetailView } from './render.js';
import { renderGitHubDeviceMatrix, handleToggleGitHubSync, fetchGitHubStatus } from '../github.js';
import { openRenameModal, openIpModal, closeAllDropdowns, requestOpenModal, requestCloseModal } from '../modals.js';
import { createIdempotencyKey } from '../idempotency.mjs';

function commandHeaders(idempotencyKey = createIdempotencyKey()) {
  return { 'Content-Type': 'application/json', 'Idempotency-Key': idempotencyKey };
}

const terminalFailureStatuses = new Set(['failed', 'timed_out', 'canceled', 'interrupted']);

export function summarizeUpgradeAllResponse(data) {
  const results = Array.isArray(data.device_results) ? data.device_results : [];
  const dispatched = Number(data.dispatched_count ?? results.filter(r => r.status === 'dispatched').length);
  const skipped = Number(data.skipped_count ?? results.filter(r => r.status === 'skipped').length);
  const failed = Number(data.failed_count ?? results.filter(r => r.status === 'failed').length);
  return { dispatched, skipped, failed, results };
}

async function fetchUpgradeJSON(url) {
  const res = await apiFetch(url);
  if (!res.ok) throw new Error(`HTTP ${res.status}`);
  return res.json();
}

export async function monitorUpgradeResults(results, targetVersion, options = {}) {
  const fetchJSON = options.fetchJSON || fetchUpgradeJSON;
  const refreshDevices = options.refreshDevices || fetchDevices;
  const sleep = options.sleep || (ms => new Promise(resolve => setTimeout(resolve, ms)));
  const timeoutMs = options.timeoutMs || 15 * 60 * 1000;
  const deadline = Date.now() + timeoutMs;
  const pending = new Map(results.filter(r => r.status === 'dispatched').map(r => [r.device_id, r]));
  const outcomes = [];

  while (pending.size > 0 && Date.now() < deadline) {
    await refreshDevices();
    for (const [deviceID, result] of pending) {
      let commandStatus = '';
      let commandError = '';
      if (result.command_id) {
        try {
          const command = await fetchJSON(`${state.serverHost}/api/v1/commands/${encodeURIComponent(result.command_id)}`);
          commandStatus = command.status || '';
          commandError = command.error_message || '';
        } catch (err) {
          commandError = err.message;
        }
      }

      if (terminalFailureStatuses.has(commandStatus)) {
        state.upgradingDevices.delete(deviceID);
        pending.delete(deviceID);
        outcomes.push({ device_id: deviceID, status: commandStatus, error: commandError });
        addLog('warn', `设备 [${deviceID}] 升级${commandStatus}: ${commandError || '未提供错误详情'}`);
        continue;
      }

      const device = state.devices.find(d => d.id === deviceID);
      if ((commandStatus === 'succeeded' || !result.command_id) && device && device.agent_version === targetVersion) {
        state.upgradingDevices.delete(deviceID);
        pending.delete(deviceID);
        outcomes.push({ device_id: deviceID, status: 'converged' });
        addLog('success', `设备 [${deviceID}] 已重启并收敛至 ${targetVersion}`);
      }
    }
    renderDevices();
    if (pending.size > 0) await sleep(2000);
  }

  for (const deviceID of pending.keys()) {
    state.upgradingDevices.delete(deviceID);
    outcomes.push({ device_id: deviceID, status: 'not_converged' });
    addLog('warn', `设备 [${deviceID}] 升级未在规定时间内收敛至 ${targetVersion}`);
  }
  renderDevices();
  return outcomes;
}

const pendingSSHPorts = new Set();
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
 const current = () => state.currentPage === 'deviceDetail' && state.currentDetailDeviceId === deviceId && state.currentDetailSection === 'settings' && document.getElementById('sshPortInput') === input;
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
    renderDeviceDetailView(deviceId, 'settings', { resetInputs: true });
    const message = document.getElementById('sshPortFeedback'); if (message) message.innerText = restore ? '已恢复客户端上报值' : '端口已保存';
   } else {
    const save = document.getElementById('sshPortSave'); if (save) save.disabled = false;
    const reset = document.getElementById('sshPortRestore'); if (reset) reset.disabled = !device.ssh_port_override;
   }
  }
  if (updated) renderDevices();
 }
}

export async function fetchDevices() {
  if (state.isFetching || pendingSSHPorts.size > 0) return;
  const portGeneration = sshPortGeneration;
  state.isFetching = true;

  const liveStatusText = document.getElementById('liveStatusText');

  try {
    const res = await apiFetch(`${state.serverHost}/api/v1/devices`);
    if (!res.ok) {
      if (liveStatusText) liveStatusText.innerText = `异常 (${res.status})`;
      return;
    }

    if (liveStatusText) liveStatusText.innerText = '实时连接中';
    const data = await res.json();
    if (portGeneration !== sshPortGeneration) return;
    state.devices = data.devices || [];
    state.serverHash = data.server_hash || '';
  } catch (err) {
    if (err.message !== 'Unauthorized') {
      if (liveStatusText) liveStatusText.innerText = '无法连接服务';
      console.error('Fetch devices network error:', err);
    }
    return;
  } finally {
    state.isFetching = false;
  }

  try {
    updateStats();
    renderDashboardSummary();
    renderDevices();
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
        curDev.ddns_domain,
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
    showToast(`全网同步触发成功 (${versionText})`);
    addLog('success', data.version ? `全网同步成功下发至各设备，最新版本号: ${data.version}` : `全网同步已下发至设备 (${versionText})`);
    await fetchDevices();
  } catch (err) {
    console.error('Failed to trigger sync all:', err);
    showToast(`全网同步失败: ${err.message}`);
    addLog('warn', `全网同步失败: ${err.message}`);
  } finally {
    if (btnSyncAll) btnSyncAll.disabled = false;
    if (syncAllIcon) syncAllIcon.classList.remove('spinning');
    if (syncAllBtnText) syncAllBtnText.innerText = '全网同步';
  }
}

export async function handleUpgradeAll() {
  const btnUpgradeAll = document.getElementById('btnUpgradeAll');
  const upgradeAllIcon = document.getElementById('upgradeAllIcon');
  const upgradeAllBtnText = document.getElementById('upgradeAllBtnText');

  if (btnUpgradeAll) btnUpgradeAll.disabled = true;
  if (upgradeAllIcon) upgradeAllIcon.classList.add('spinning');
  if (upgradeAllBtnText) upgradeAllBtnText.innerText = '下发中...';
  addLog('info', '正在读取 Agent 发布通道并准备批量升级...');

  try {
    const versionRes = await apiFetch(`${state.serverHost}/api/v2/system/version-status`);
    if (!versionRes.ok) throw new Error(`版本检查 HTTP ${versionRes.status}`);
    const versionStatus = await versionRes.json();
    const agent = versionStatus.agent || {};
    if (agent.status !== 'available' || !agent.snapshot_id || !agent.latest_version) {
      throw new Error(agent.error_message || 'Agent Release 暂不可用');
    }
    const deviceIDs = state.devices.map(device => device.id);
    const summaryText = `目标 ${agent.latest_version}，设备 ${deviceIDs.length} 台，离线 ${agent.device_summary?.offline || 0} 台。`;
    if (!confirm(`确认批量升级？${summaryText}`)) return;
    if (!confirm('再次确认：升级会重启在线 Agent，离线及不可升级设备将被跳过。')) return;

    const res = await apiFetch(`${state.serverHost}/api/v2/devices/upgrade-batch`, {
      method: 'POST',
	  headers: commandHeaders(),
      body: JSON.stringify({ snapshot_id: agent.snapshot_id, device_ids: deviceIDs })
    });

    const data = await res.json().catch(() => ({}));
    if (!res.ok) {
      if (!(res.status === 409 && Array.isArray(data.device_results) && !data.error)) {
        throw new Error(data.message || data.error || `HTTP ${res.status}`);
      }
    }

    const summary = summarizeUpgradeAllResponse(data);
    showToast(`升级分发：成功 ${summary.dispatched}，跳过 ${summary.skipped}，失败 ${summary.failed}`);
    addLog(summary.failed > 0 ? 'warn' : 'success', `全网升级分发完成：成功 ${summary.dispatched}，跳过 ${summary.skipped}，失败 ${summary.failed}`);
    summary.results.filter(result => result.status !== 'dispatched').forEach(result => {
      addLog(result.status === 'failed' ? 'warn' : 'info', `设备 [${result.device_id}] ${result.status}: ${result.reason || result.message || '-'}`);
    });

    summary.results.filter(result => result.status === 'dispatched').forEach(result => state.upgradingDevices.add(result.device_id));
    renderDevices();
    void monitorUpgradeResults(summary.results, data.target_version || agent.latest_version);
  } catch (err) {
    console.error('Failed to trigger upgrade all:', err);
    showToast(`全网升级失败: ${err.message}`);
    addLog('warn', `全网升级失败: ${err.message}`);
  } finally {
    if (btnUpgradeAll) btnUpgradeAll.disabled = false;
    if (upgradeAllIcon) upgradeAllIcon.classList.remove('spinning');
    if (upgradeAllBtnText) upgradeAllBtnText.innerText = '全网升级';
  }
}

export async function shutdownDevice(button) {
  const devID = button.dataset.id;
  const hostname = button.dataset.hostname || devID;
  const alias = button.dataset.alias;
  const displayName = alias ? `${alias} (${hostname})` : hostname;

  if (!confirm(`确定要远程关机设备 "${displayName}" 吗？该操作将向目标主机下发关机指令。`)) {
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

    showToast(`已向 ${displayName} 下发关机指令`);
    addLog('warn', `远程关机指令已成功派发至设备 [${displayName}]`);
  } catch (err) {
    console.error('Failed to shutdown device:', err);
    showToast(`关机请求失败: ${err.message}`);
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
    showToast(`设备 ${hostname} 尚未上报物理 MAC 地址，无法发送唤醒包`);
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

    showToast(`已向 ${hostname} 发送 WOL 魔术包`);
    addLog('success', `WOL 唤醒包已成功广播至 [${hostname}] (${mac})`);
  } catch (err) {
    console.error('Failed to wake device:', err);
    showToast(`唤醒请求失败: ${err.message}`);
    addLog('warn', `唤醒设备 [${hostname}] 失败: ${err.message}`);
  } finally {
    setTimeout(() => {
      state.wakingDevices.delete(devID);
      renderDevices();
    }, 4000);
  }
}

export async function upgradeDevice(button) {
  const devID = button.dataset.id;
  const hostname = button.dataset.hostname || devID;

  button.disabled = true;
  state.upgradingDevices.add(devID);
  addLog('info', `向设备 [${hostname}] 发送通道内自升级指令...`);

  try {
    const res = await apiFetch(`${state.serverHost}/api/v1/devices/${encodeURIComponent(devID)}/upgrade`, {
      method: 'POST',
	  headers: commandHeaders()
    });

    if (!res.ok) {
      const errText = await res.text();
      throw new Error(errText || `HTTP ${res.status}`);
    }

    showToast(`已向 ${hostname} 下发自升级指令`);
    addLog('success', `升级指令已成功推送到设备 [${hostname}]`);
  } catch (err) {
    console.error('Failed to upgrade device:', err);
    showToast(`升级指令下发失败: ${err.message}`);
    addLog('warn', `升级设备 [${hostname}] 失败: ${err.message}`);
  } finally {
    setTimeout(() => {
      state.upgradingDevices.delete(devID);
      renderDevices();
    }, 5000);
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

    showToast(`设备 ${hostname} 密钥同步已触发`);
    addLog('success', `设备 [${hostname}] 同步指令下发成功`);
    await fetchDevices();
  } catch (err) {
    console.error('Failed to sync device:', err);
    showToast(`设备同步失败: ${err.message}`);
    addLog('warn', `设备 [${hostname}] 同步失败: ${err.message}`);
  } finally {
    button.disabled = false;
  }
}

export async function deleteDevice(id, hostname) {
  const name = hostname || id;
  if (!confirm(`确定要从控制平面中移除设备 "${name}" 吗？`)) {
    return;
  }

  addLog('info', `正在移除设备 [${name}]...`);
  try {
    const res = await apiFetch(`${state.serverHost}/api/v1/devices/${encodeURIComponent(id)}`, {
      method: 'DELETE'
    });

    if (!res.ok) {
      throw new Error(`HTTP ${res.status}`);
    }

    showToast(`设备 "${name}" 已成功移除`);
    addLog('success', `设备 [${name}] 已从注册表中移除`);
    await fetchDevices();
  } catch (err) {
    console.error('Failed to delete device:', err);
    showToast(`移除设备失败: ${err.message}`);
    addLog('warn', `移除设备 [${name}] 失败: ${err.message}`);
  }
}

export function attachDeviceCardEvents() {
  // Rename buttons
  document.querySelectorAll('.btn-rename-device').forEach(btn => {
    btn.addEventListener('click', (e) => {
      e.stopPropagation();
      openRenameModal(btn.dataset.id, btn.dataset.hostname, btn.dataset.alias, btn.dataset.mac);
    });
  });

  // Copy IP chips
  document.querySelectorAll('.btn-copy-ip').forEach(chip => {
    chip.addEventListener('click', (e) => {
      e.stopPropagation();
      copyToClipboard(chip.dataset.ip, 'IP 已复制');
    });
  });

  // View all IPs
  document.querySelectorAll('.btn-view-ips').forEach(btn => {
    btn.addEventListener('click', (e) => {
      e.stopPropagation();
      const d = state.devices.find(x => x.id === btn.dataset.id);
      if (!d) return;
      const { ipv4, ipv6 } = filterAndClassifyIPs(d.addresses);
      openIpModal(d.hostname || d.id, btn.dataset.type, btn.dataset.type === 'IPv4' ? ipv4 : ipv6);
    });
  });

  // SSH Copy Box
  document.querySelectorAll('.btn-ssh-box').forEach(btn => {
    btn.addEventListener('click', () => {
      const sshCmd = btn.dataset.ssh;
      copyToClipboard(sshCmd, 'SSH 命令已复制');
      btn.classList.add('copied');
      const textSpan = btn.querySelector('.ssh-btn-text');
      if (textSpan) textSpan.innerText = '已复制!';
      setTimeout(() => {
        btn.classList.remove('copied');
        if (textSpan) textSpan.innerText = '复制';
      }, 1500);
    });
  });

  // WOL Wake
  document.querySelectorAll('.btn-wake-device').forEach(btn => {
    btn.addEventListener('click', () => {
      wakeDevice(btn);
    });
  });

  // More Actions toggle
  document.querySelectorAll('.btn-more-actions').forEach(btn => {
    btn.addEventListener('click', (e) => {
      e.stopPropagation();
      const devID = btn.dataset.id;
      const menu = document.getElementById(`dropdown-${devID}`);
      if (!menu) return;
      const isOpen = menu.classList.contains('is-open');
      closeAllDropdowns();
      if (!isOpen) {
        menu.classList.add('is-open');
        state.openDropdownDevID = devID;
        btn.setAttribute('aria-expanded', 'true');
      }
    });
  });

  // Menu Sync single device
  document.querySelectorAll('.btn-menu-sync').forEach(btn => {
    btn.addEventListener('click', (e) => {
      e.stopPropagation();
      closeAllDropdowns();
      syncDevice(btn);
    });
  });

  // Menu Upgrade single device
  document.querySelectorAll('.btn-menu-upgrade').forEach(btn => {
    btn.addEventListener('click', (e) => {
      e.stopPropagation();
      closeAllDropdowns();
      upgradeDevice(btn);
    });
  });

  // Menu Remote shutdown single device
  document.querySelectorAll('.btn-menu-shutdown').forEach(btn => {
    btn.addEventListener('click', (e) => {
      e.stopPropagation();
      closeAllDropdowns();
      shutdownDevice(btn);
    });
  });

  // Menu Delete single device
  document.querySelectorAll('.btn-menu-del').forEach(btn => {
    btn.addEventListener('click', (e) => {
      e.stopPropagation();
      closeAllDropdowns();
      deleteDevice(btn.dataset.id, btn.dataset.hostname);
    });
  });

  // Menu Share device
  document.querySelectorAll('.btn-share-device').forEach(btn => {
    btn.addEventListener('click', (e) => {
      e.stopPropagation();
      closeAllDropdowns();
      openDeviceShareModal(btn.dataset.id, btn.dataset.hostname);
    });
  });

  // Menu Transfer device ownership
  document.querySelectorAll('.btn-transfer-device').forEach(btn => {
    btn.addEventListener('click', (e) => {
      e.stopPropagation();
      closeAllDropdowns();
      openDeviceTransferModal(btn.dataset.id, btn.dataset.hostname);
    });
  });

  // GitHub Sync Toggle on Device Cards
  document.querySelectorAll('.gh-sync-check').forEach(checkbox => {
    checkbox.addEventListener('change', async (e) => {
      const target = e.target;
      const devID = target.dataset.id;
      const enabled = Boolean(target.checked);
      target.disabled = true;
      const ok = await handleToggleGitHubSync(devID, enabled, async () => {
        await fetchDevices();
        await fetchGitHubStatus();
      });
      if (!ok) {
        target.checked = !enabled;
      }
      target.disabled = false;
    });
  });

  // View Health Modal
  document.querySelectorAll('.btn-view-health').forEach(btn => {
    btn.addEventListener('click', (e) => {
      e.stopPropagation();
      openHealthModal(btn.dataset.id, btn);
    });
  });

  // Modal close buttons
  const closeHealthBtn = document.getElementById('closeHealthModalBtn');
  const closeHealthFooterBtn = document.getElementById('closeHealthModalBtnFooter');
  if (closeHealthBtn) closeHealthBtn.onclick = () => closeHealthModal();
  if (closeHealthFooterBtn) closeHealthFooterBtn.onclick = () => closeHealthModal();
}

export function closeHealthModal() {
  requestCloseModal('deviceHealthModal');
}

export const HEALTH_EVENT_TYPE_LABELS = {
  opened: { text: '异常产生', className: 'status-error' },
  resolved: { text: '已恢复', className: 'status-synced' },
  changed: { text: '状态变更', className: 'status-pending' }
};

export const HEALTH_REASON_CODE_LABELS = {
  device_offline: '设备离线',
  heartbeat_stale: '心跳陈旧',
  device_never_seen: '从未上报',
  agent_version_outdated: '客户端版本过旧',
  agent_version_invalid: '客户端版本非法',
  ssh_sync_failed: 'SSH 密钥同步失败',
  ssh_key_drift: 'SSH 密钥配置漂移',
  ddns_sync_failed: 'DDNS 解析同步失败',
  ddns_no_valid_address: '未检测到有效 IPv6',
  ddns_address_drift: 'DDNS 解析记录漂移',
  ddns_prefix_stale: 'IPv6 网络前缀陈旧',
  upgrade_failed: '自升级执行失败',
  upgrade_not_converged: '自升级未收敛',
  disk_space_low: '磁盘空间不足',
  memory_pressure: '内存压力偏高'
};

export function formatHealthEventType(type) {
  const normalized = (type || '').toLowerCase();
  const entry = HEALTH_EVENT_TYPE_LABELS[normalized];
  if (entry) {
    return { label: entry.text, className: entry.className };
  }
  return {
    label: (type || '').toUpperCase() || 'UNKNOWN',
    className: 'status-secondary'
  };
}

export function formatHealthReasonCode(code) {
  if (!code) return { label: '未知原因', code: '' };
  const label = HEALTH_REASON_CODE_LABELS[code];
  return {
    label: label || code,
    code: code
  };
}

export function renderHealthEventsTimeline(events) {
  if (!events || events.length === 0) {
    return `<div class="text-muted" style="padding:6px 0;">暂无状态变动历史记录。</div>`;
  }
  return events.map(ev => {
    const typeInfo = formatHealthEventType(ev.type);
    const reasonInfo = formatHealthReasonCode(ev.reason_code);
    const timeStr = ev.occurred_at ? new Date(ev.occurred_at).toLocaleTimeString() : '-';
    const showCodeTag = reasonInfo.code && reasonInfo.label !== reasonInfo.code;
    return `
      <div class="health-event-item" style="display:flex;align-items:center;justify-content:space-between;padding:6px 8px;background:rgba(255,255,255,0.02);border-radius:4px;gap:8px;">
        <div style="display:flex;align-items:center;gap:6px;min-width:0;flex:1;">
          <span class="status-badge ${typeInfo.className}" style="font-size:0.65rem;flex-shrink:0;">${escapeHTML(typeInfo.label)}</span>
          <span style="font-weight:600;font-size:0.8rem;color:var(--text-primary);overflow:hidden;text-overflow:ellipsis;white-space:nowrap;" title="${escapeHTML(reasonInfo.code)}">${escapeHTML(reasonInfo.label)}</span>
          ${showCodeTag ? `<span class="font-mono text-muted" style="font-size:0.68rem;flex-shrink:0;opacity:0.75;">(${escapeHTML(reasonInfo.code)})</span>` : ''}
        </div>
        <span class="text-muted" style="font-size:0.72rem;flex-shrink:0;white-space:nowrap;">${escapeHTML(timeStr)}</span>
      </div>
    `;
  }).join('');
}

let healthModalSeq = 0;

export async function openHealthModal(deviceID, triggerEl) {
  const reqSeq = ++healthModalSeq;
  const d = state.devices.find(dev => dev.id === deviceID);
  if (!d) return;

  if (!requestOpenModal('deviceHealthModal', triggerEl)) return;

  const title = document.getElementById('healthModalTitle');
  const subtitle = document.getElementById('healthModalSubtitle');
  const badge = document.getElementById('healthModalStatusBadge');
  const reasonsList = document.getElementById('healthModalReasonsList');
  const factsGrid = document.getElementById('healthModalFactsGrid');
  const timeline = document.getElementById('healthModalEventsTimeline');

  if (title) title.innerText = d.alias ? `${d.alias} (${d.hostname || d.id})` : (d.hostname || d.id);
  if (subtitle) subtitle.innerText = `设备 ID: ${d.id} • OS: ${d.os || 'unknown'} (${d.arch || ''}) • Agent: ${d.agent_version || '-'}`;

  const h = d.health;
  const status = h ? h.status : 'unknown';
  let statusBg = 'rgba(16, 185, 129, 0.1)';
  let statusColor = 'var(--emerald)';
  let statusText = 'HEALTHY (健康)';
  if (status === 'degraded') {
    statusBg = 'rgba(245, 158, 11, 0.1)';
    statusColor = '#f59e0b';
    statusText = 'DEGRADED (注意 / 异常)';
  } else if (status === 'offline') {
    statusBg = 'rgba(239, 68, 68, 0.1)';
    statusColor = '#ef4444';
    statusText = 'OFFLINE (离线)';
  } else if (status === 'unknown') {
    statusBg = 'rgba(148, 163, 184, 0.1)';
    statusColor = 'var(--text-muted)';
    statusText = 'UNKNOWN (未知)';
  }

  if (badge) {
    badge.style.background = statusBg;
    badge.style.color = statusColor;
    badge.style.border = `1px solid ${statusColor}`;
    badge.innerText = statusText;
  }

  // Reasons list
  if (reasonsList) {
    if (!h || !h.reasons || h.reasons.length === 0) {
      reasonsList.innerHTML = `<div class="text-muted" style="font-size:0.8rem;padding:8px 0;">该设备当前无活跃异常规则。</div>`;
    } else {
      reasonsList.innerHTML = h.reasons.map(r => `
        <div style="background:rgba(255,255,255,0.03);border-radius:6px;padding:8px 10px;border-left:3px solid ${r.severity === 'critical' ? '#ef4444' : '#f59e0b'};">
          <div style="display:flex;align-items:center;justify-content:space-between;margin-bottom:4px;">
            <span class="font-mono" style="font-weight:700;font-size:0.8rem;color:#f8fafc;">${escapeHTML(r.code)}</span>
            <span style="font-size:0.7rem;text-transform:uppercase;color:${r.severity === 'critical' ? '#ef4444' : '#f59e0b'};font-weight:600;">${escapeHTML(r.severity)}</span>
          </div>
          <div style="font-size:0.78rem;color:var(--text-primary);margin-bottom:4px;">${escapeHTML(r.summary)}</div>
          ${r.suggested_action ? `<div style="font-size:0.72rem;color:#38bdf8;">建议操作: ${escapeHTML(r.suggested_action)}</div>` : ''}
        </div>
      `).join('');
    }
  }

  // Facts Grid
  if (factsGrid) {
    const facts = (h && h.facts) || d.runtime;
    if (!facts) {
      factsGrid.innerHTML = `<div class="text-muted" style="grid-column:1/-1;font-size:0.8rem;">该设备尚未上报最小运行指标 (需运行 v0.6.0+ Agent)。</div>`;
    } else {
      const hasMemoryFacts = Number.isFinite(facts.memory_total_bytes)
        && Number.isFinite(facts.memory_available_bytes)
        && facts.memory_total_bytes > 0
        && facts.memory_available_bytes > 0
        && facts.memory_available_bytes <= facts.memory_total_bytes;
      const memTotalMB = hasMemoryFacts ? Math.round(facts.memory_total_bytes / (1024 * 1024)) : 0;
      const memAvailMB = hasMemoryFacts ? Math.round(facts.memory_available_bytes / (1024 * 1024)) : 0;
      const memUsedRatio = hasMemoryFacts ? Math.round(((facts.memory_total_bytes - facts.memory_available_bytes) / facts.memory_total_bytes) * 100) : 0;
      const memoryLabel = hasMemoryFacts ? `内存使用率 (${memUsedRatio}%)` : '内存使用率';
      const memoryValue = hasMemoryFacts ? `${memTotalMB - memAvailMB} / ${memTotalMB} MiB` : '-';

      const hasDiskFacts = Number.isFinite(facts.disk_total_bytes)
        && Number.isFinite(facts.disk_available_bytes)
        && facts.disk_total_bytes > 0
        && facts.disk_available_bytes >= 0
        && facts.disk_available_bytes <= facts.disk_total_bytes;
      const diskTotalGB = hasDiskFacts ? (facts.disk_total_bytes / (1024 * 1024 * 1024)).toFixed(1) : 0;
      const diskAvailGB = hasDiskFacts ? (facts.disk_available_bytes / (1024 * 1024 * 1024)).toFixed(1) : 0;
      const diskUsedRatio = hasDiskFacts && Number(diskTotalGB) > 0 ? Math.round(((facts.disk_total_bytes - facts.disk_available_bytes) / facts.disk_total_bytes) * 100) : 0;
      const diskMountLabel = facts.disk_mount || '/';
      const diskLabel = hasDiskFacts ? `磁盘使用率 [${escapeHTML(diskMountLabel)}] (${diskUsedRatio}%)` : `磁盘使用率 [${escapeHTML(diskMountLabel)}]`;
      const diskValue = hasDiskFacts ? `${(diskTotalGB - diskAvailGB).toFixed(1)} / ${diskTotalGB} GiB` : '-';

      factsGrid.innerHTML = `
        <div>
          <div style="font-size:0.7rem;color:var(--text-muted);margin-bottom:2px;">CPU / 负载</div>
          <div style="font-size:0.85rem;font-weight:600;">${facts.logical_cpu_count || '-'} 核 • Load: ${facts.load_1 !== undefined && facts.load_1 !== null ? facts.load_1.toFixed(2) : '-'}</div>
        </div>
        <div>
          <div style="font-size:0.7rem;color:var(--text-muted);margin-bottom:2px;">运行时间 (Uptime)</div>
          <div style="font-size:0.85rem;font-weight:600;">${facts.uptime_seconds ? Math.round(facts.uptime_seconds / 3600) + ' 小时' : '-'}</div>
        </div>
        <div>
          <div style="font-size:0.7rem;color:var(--text-muted);margin-bottom:2px;">${memoryLabel}</div>
          <div style="font-size:0.82rem;font-weight:600;">${memoryValue}</div>
        </div>
        <div>
          <div style="font-size:0.7rem;color:var(--text-muted);margin-bottom:2px;">${diskLabel}</div>
          <div style="font-size:0.82rem;font-weight:600;">${diskValue}</div>
        </div>
      `;
    }
  }

  // Timeline
  if (timeline) {
    timeline.innerHTML = `<div class="text-muted">正在加载历史变动记录...</div>`;
    try {
      const res = await apiFetch(`${state.serverHost}/api/v1/devices/${encodeURIComponent(d.id)}/health/events?limit=10`);
      if (reqSeq !== healthModalSeq) return;
      if (res.ok) {
        const data = await res.json();
        if (reqSeq !== healthModalSeq) return;
        const events = data.events || [];
        timeline.innerHTML = renderHealthEventsTimeline(events);
      } else {
        timeline.innerHTML = `<div class="text-muted">无法拉取历史记录</div>`;
      }
    } catch (e) {
      if (reqSeq !== healthModalSeq) return;
      timeline.innerHTML = `<div class="text-muted">加载历史异常: ${escapeHTML(e.message)}</div>`;
    }
  }
}

// ----------------- 设备共享与转移模态框交互 -----------------

export async function openDeviceShareModal(deviceId, hostname) {
  state.currentShareDeviceId = deviceId;
  const modal = document.getElementById('deviceShareModal');
  const title = document.getElementById('shareModalDeviceTitle');
  const userSelect = document.getElementById('shareTargetUserSelect');
  const alert = document.getElementById('shareModalAlert');

  if (alert) {
    alert.classList.add('hidden');
    alert.innerText = '';
  }
  if (title) title.innerText = `${hostname || deviceId} (${deviceId})`;
  if (modal) modal.classList.remove('hidden');

  // 拉取现有用户列表以填充选择框
  if (userSelect) {
    userSelect.innerHTML = `<option value="">正在加载用户列表...</option>`;
    try {
      const uRes = await apiFetch(`${state.serverHost}/api/v1/users`);
      if (uRes.ok) {
        const uData = await uRes.json();
        const users = uData.users || [];
        const candidates = users.filter(u => u.id !== state.currentUser?.id);
        if (candidates.length === 0 && state.currentUser?.role && state.currentUser.role !== 'owner') {
          userSelect.innerHTML = `<option value="">仅 Owner 可获取全量用户列表</option>`;
        } else {
          userSelect.innerHTML = `<option value="">请选择目标用户...</option>` +
            users.map(u => `<option value="${escapeHTML(u.id)}">${escapeHTML(u.username)} (${escapeHTML(u.role)})</option>`).join('');
        }
      }
    } catch (_) {
      userSelect.innerHTML = `<option value="">无法加载用户列表</option>`;
    }
  }

  await refreshDeviceGrants(deviceId);
}

export function closeDeviceShareModal() {
  const modal = document.getElementById('deviceShareModal');
  if (modal) modal.classList.add('hidden');
  state.currentShareDeviceId = '';
}

async function refreshDeviceGrants(deviceId) {
  const container = document.getElementById('deviceGrantsList');
  if (!container) return;
  container.innerHTML = `<div class="text-muted text-xs">正在拉取已授权清单...</div>`;

  try {
    const res = await apiFetch(`${state.serverHost}/api/v1/devices/${deviceId}/grants`);
    if (!res.ok) {
      container.innerHTML = `<div class="text-rose text-xs">获取授权列表失败</div>`;
      return;
    }
    const data = await res.json();
    const grants = data.grants || [];
    if (grants.length === 0) {
      container.innerHTML = `<div class="text-muted text-xs py-2">当前设备未向任何其他用户共享。</div>`;
      return;
    }

    container.innerHTML = grants.map(g => {
      const levelTextMap = { read: '只读 (Read)', operate: '操作 (Operate)', manage: '管理 (Manage)' };
      return `
        <div class="grant-item-row">
          <div>
            <span class="font-mono font-medium text-xs">${escapeHTML(g.user_id)}</span>
            <span class="badge badge-secondary ml-2">${levelTextMap[g.level] || g.level}</span>
          </div>
          <button class="btn btn-xs btn-danger-ghost" data-device-id="${escapeHTML(g.device_id)}" data-user-id="${escapeHTML(g.user_id)}" onclick="window.handleRevokeGrant(this.dataset.deviceId, this.dataset.userId)">撤销</button>
        </div>
      `;
    }).join('');
  } catch (err) {
    container.innerHTML = `<div class="text-rose text-xs">获取授权异常: ${escapeHTML(err.message)}</div>`;
  }
}

export async function handlePutGrantSubmit(e) {
  if (e) e.preventDefault();
  if (!state.currentShareDeviceId) return;

  const userSelect = document.getElementById('shareTargetUserSelect');
  const levelSelect = document.getElementById('shareLevelSelect');
  const alert = document.getElementById('shareModalAlert');

  const targetUserId = userSelect ? userSelect.value : '';
  const level = levelSelect ? levelSelect.value : 'read';

  if (!targetUserId) {
    if (alert) {
      alert.innerText = '请选择目标获授权用户';
      alert.classList.remove('hidden');
    }
    return;
  }

  try {
    const res = await apiFetch(`${state.serverHost}/api/v1/devices/${state.currentShareDeviceId}/grants/${targetUserId}`, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ level })
    });

    if (!res.ok) {
      let msg = '授权失败';
      try {
        const errJson = await res.json();
        if (errJson.message) msg = errJson.message;
      } catch (_) {}
      if (alert) {
        alert.innerText = msg;
        alert.classList.remove('hidden');
      }
      return;
    }

    showToast('设备共享授权已成功下发');
    if (alert) alert.classList.add('hidden');
    await refreshDeviceGrants(state.currentShareDeviceId);
  } catch (err) {
    if (alert) {
      alert.innerText = err.message || '网络异常';
      alert.classList.remove('hidden');
    }
  }
}

export async function handleRevokeGrant(deviceId, userId) {
  if (!confirm(`确认撤销用户 [${userId}] 对该设备的访问授权？`)) return;

  try {
    const res = await apiFetch(`${state.serverHost}/api/v1/devices/${deviceId}/grants/${userId}`, {
      method: 'DELETE'
    });
    if (!res.ok) {
      showToast('撤销授权失败');
      return;
    }
    showToast('已撤销该用户的设备访问授权');
    await refreshDeviceGrants(deviceId);
  } catch (err) {
    showToast(`撤销异常: ${err.message}`);
  }
}

export async function openDeviceTransferModal(deviceId, hostname) {
  state.currentTransferDeviceId = deviceId;
  const modal = document.getElementById('deviceTransferModal');
  const title = document.getElementById('transferModalDeviceTitle');
  const userSelect = document.getElementById('transferNewOwnerSelect');
  const alert = document.getElementById('transferModalAlert');

  if (title) title.innerText = `${hostname || deviceId} (${deviceId})`;
  if (alert) {
    alert.classList.add('hidden');
    alert.innerText = '';
  }
  if (modal) modal.classList.remove('hidden');

  if (userSelect) {
    userSelect.innerHTML = `<option value="">正在加载用户列表...</option>`;
    try {
      const uRes = await apiFetch(`${state.serverHost}/api/v1/users`);
      if (uRes.ok) {
        const uData = await uRes.json();
        const users = uData.users || [];
        userSelect.innerHTML = `<option value="">请选择新所有者...</option>` +
          users.map(u => `<option value="${escapeHTML(u.id)}">${escapeHTML(u.username)} (${u.role})</option>`).join('');
      }
    } catch (_) {
      userSelect.innerHTML = `<option value="">无法加载用户列表</option>`;
    }
  }
}

export function closeDeviceTransferModal() {
  const modal = document.getElementById('deviceTransferModal');
  if (modal) modal.classList.add('hidden');
  state.currentTransferDeviceId = '';
}

export async function handleTransferSubmit(e) {
  if (e) e.preventDefault();
  if (!state.currentTransferDeviceId) return;

  const userSelect = document.getElementById('transferNewOwnerSelect');
  const alert = document.getElementById('transferModalAlert');
  const newOwnerId = userSelect ? userSelect.value : '';

  if (!newOwnerId) {
    if (alert) {
      alert.innerText = '请选择新所有者用户';
      alert.classList.remove('hidden');
    }
    return;
  }

  if (!confirm(`确认将设备所有权转移给用户 [${newOwnerId}]？\n\n转移后原所有者将默认失去该设备的管理权限。`)) return;

  const targetDeviceId = state.currentTransferDeviceId;
  try {
    const res = await apiFetch(`${state.serverHost}/api/v1/devices/${encodeURIComponent(targetDeviceId)}/transfer`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ new_owner_id: newOwnerId })
    });

    if (!res.ok) {
      let msg = '所有权转移失败';
      try {
        const errJson = await res.json();
        if (errJson.message) msg = errJson.message;
      } catch (_) {}
      if (alert) {
        alert.innerText = msg;
        alert.classList.remove('hidden');
      }
      return;
    }

    closeDeviceTransferModal();
    showToast('设备所有权已成功转移');
    addLog('info', `设备 [${targetDeviceId}] 所有权已转移至用户 [${newOwnerId}]`);
    await fetchDevices();
    renderDevices();
  } catch (err) {
    if (alert) {
      alert.innerText = err.message || '网络异常';
      alert.classList.remove('hidden');
    }
  }
}

export async function handleDetailShutdown(deviceId, hostname) {
  if (!confirm(`确认要远程关闭设备 [${hostname || deviceId}] 吗？`)) return;
  if (!confirm(`再次确认：关机后无法通过网络连接该设备，仅支持在同一局域网内通过 WOL 唤醒或物理开机。`)) return;
  try {
    const res = await apiFetch(`${state.serverHost}/api/v1/devices/${encodeURIComponent(deviceId)}/shutdown`, {
      method: 'POST',
      headers: commandHeaders(),
      body: JSON.stringify({ reason: 'web_console_user_action' })
    });
    if (!res.ok) throw new Error(`HTTP ${res.status}`);
    showToast('已下发远程关机指令');
    addLog('warn', `设备 [${deviceId}] 关机指令已下发`);
    fetchDevices();
  } catch (err) {
    showToast(`关机失败: ${err.message}`, 'error');
  }
}

export async function handleDetailRemove(deviceId, hostname) {
  if (!confirm(`确认要移除设备 [${hostname || deviceId}] 吗？该操作不可逆。`)) return;
  if (!confirm(`再次确认：移除后该设备将无法访问控制平面，需重新通过安装命令接入。`)) return;
  try {
    const res = await apiFetch(`${state.serverHost}/api/v1/devices/${encodeURIComponent(deviceId)}`, {
      method: 'DELETE',
      headers: commandHeaders()
    });
    if (!res.ok) throw new Error(`HTTP ${res.status}`);
    showToast('设备已成功移除');
    addLog('warn', `设备 [${deviceId}] 已被移除`);
    if (typeof window !== 'undefined') {
      window.location.hash = '#/devices';
    }
    fetchDevices();
  } catch (err) {
    showToast(`移除设备失败: ${err.message}`, 'error');
  }
}

export async function handleDetailSync(deviceId, hostname) {
  try {
    const res = await apiFetch(`${state.serverHost}/api/v1/devices/${encodeURIComponent(deviceId)}/sync`, {
      method: 'POST',
      headers: commandHeaders()
    });
    if (!res.ok) throw new Error(`HTTP ${res.status}`);
    showToast(`已向设备 [${hostname || deviceId}] 触发配置同步`);
    fetchDevices();
  } catch (err) {
    showToast(`同步失败: ${err.message}`, 'error');
  }
}

let deviceDomainBindingsSeq = 0;
let deviceDetailGrantsSeq = 0;

export async function loadDeviceDetailGrants(deviceId) {
  const container = document.getElementById('deviceDetailGrantsList');
  if (!container || !deviceId) return;
  const reqSeq = ++deviceDetailGrantsSeq;
  try {
    const res = await apiFetch(`${state.serverHost}/api/v1/devices/${encodeURIComponent(deviceId)}/grants`);
    if (reqSeq !== deviceDetailGrantsSeq || container.dataset?.deviceId !== deviceId) return;
    if (!res.ok) {
      container.innerHTML = `<p class="text-muted font-sm">无法加载共享授权清单（HTTP ${res.status}）</p>`;
      return;
    }
    const data = await res.json();
    if (reqSeq !== deviceDetailGrantsSeq || container.dataset?.deviceId !== deviceId) return;
    const grants = Array.isArray(data.grants) ? data.grants : [];
    if (grants.length === 0) {
      container.innerHTML = '<p class="text-muted font-sm">当前设备未向其他用户共享授权。</p>';
      return;
    }
    const levelTextMap = { read: '只读 (Read)', operate: '操作 (Operate)', manage: '管理 (Manage)' };
    container.innerHTML = `<div class="shared-users-list">${grants.map(g => `
      <div class="shared-user-row" style="display:flex; justify-content:space-between; padding:6px 0; border-bottom:1px solid var(--border-color);">
        <span class="font-mono text-xs">${escapeHTML(g.username || g.user_id)}</span>
        <span class="badge badge-secondary font-sm">${escapeHTML(levelTextMap[g.level] || g.level || 'read')}</span>
      </div>
    `).join('')}</div>`;
  } catch (err) {
    if (reqSeq !== deviceDetailGrantsSeq || container.dataset?.deviceId !== deviceId) return;
    container.innerHTML = `<p class="text-muted font-sm">加载共享授权失败: ${escapeHTML(err.message)}</p>`;
  }
}

export async function loadDeviceDomainBindings(deviceId) {
  const panel = document.getElementById('deviceDomainBindings');
  if (!panel) return;
  const reqSeq = ++deviceDomainBindingsSeq;
  try {
    const response = await apiFetch(`${state.serverHost}/api/v1/devices/${encodeURIComponent(deviceId)}/domain-bindings`);
    const data = await response.json();
    if (reqSeq !== deviceDomainBindingsSeq || panel.dataset?.deviceId !== deviceId) return;
    if (!response.ok) throw new Error(data.error || `HTTP ${response.status}`);
    panel.dataset.revision = String(data.revision || 0);
    const list = document.getElementById('deviceDomainBindingList');
    if (list) list.innerHTML = renderDeviceDomainBindingRows(deviceId, data.bindings || []);
  } catch (error) {
	if (reqSeq !== deviceDomainBindingsSeq || panel.dataset?.deviceId !== deviceId) return;
	const list = document.getElementById('deviceDomainBindingList');
	if (list) list.textContent = `域名状态暂不可用：${error.message}`;
  }
}

export function toggleDeviceDomainBindingType() {
  const typeEl = document.getElementById('deviceDomainBindingType');
  const cnameFields = document.getElementById('deviceDomainBindingCnameFields');
  const input = document.getElementById('deviceDomainBindingInput');
  const isCname = (typeEl?.value || 'AAAA').toUpperCase() === 'CNAME';
  if (cnameFields) cnameFields.style.display = isCname ? 'flex' : 'none';
  if (input) input.placeholder = isCname ? '例如 app.rokilai.online' : '例如 mbp.rokilai.online';
}

export function renderDeviceDomainBindingRows(deviceId, bindings) {
  if (!bindings.length) return '<div class="text-muted font-sm">暂无受管域名</div>';
  return bindings.map(binding => {
    const recordType = (binding.record_type || 'AAAA').toUpperCase();
    const typeBadge = `<span class="domain-binding-badge domain-binding-badge-${recordType.toLowerCase()}">${escapeHTML(recordType)}</span>`;
    const proxyBadge = binding.proxied ? '<span class="domain-binding-badge domain-binding-badge-proxied">代理</span>' : '';
    const targetValue = recordType === 'CNAME'
      ? (binding.target_fqdn || binding.provider_target || '')
      : (binding.provider_ipv6 || binding.desired_ipv6 || '');
    const targetLine = targetValue
      ? `<div class="text-muted font-sm">${recordType === 'CNAME' ? '→ ' : ''}${escapeHTML(targetValue)}</div>`
      : '';
    const errorLine = binding.last_error
      ? `<div class="text-danger font-sm">${escapeHTML(binding.last_error)}</div>`
      : '';
    const enableLabel = binding.config_state === 'observing' ? '确认接管' : '重新启用';
    const primaryAction = binding.config_state === 'disabled' || binding.config_state === 'observing'
      ? `<button class="btn btn-primary" data-device-id="${escapeHTML(deviceId)}" data-binding-id="${escapeHTML(binding.binding_id)}" data-revision="${escapeHTML(String(binding.revision))}" onclick="enableDeviceDomainBinding(this.dataset.deviceId, this.dataset.bindingId, Number(this.dataset.revision))">${enableLabel}</button>`
      : `<button class="btn btn-secondary" data-device-id="${escapeHTML(deviceId)}" data-binding-id="${escapeHTML(binding.binding_id)}" data-revision="${escapeHTML(String(binding.revision))}" onclick="disableDeviceDomainBinding(this.dataset.deviceId, this.dataset.bindingId, Number(this.dataset.revision))">禁用</button>`;
    return `<div class="detail-row"><div><div class="domain-binding-title"><strong>${escapeHTML(binding.fqdn)}</strong>${typeBadge}${proxyBadge}</div>${targetLine}<div class="text-muted font-sm">${escapeHTML(binding.config_state)} / ${escapeHTML(binding.runtime_state)}</div>${errorLine}</div><div class="detail-actions">${primaryAction}<button class="btn btn-danger" data-device-id="${escapeHTML(deviceId)}" data-binding-id="${escapeHTML(binding.binding_id)}" data-revision="${escapeHTML(String(binding.revision))}" onclick="deleteDeviceDomainBinding(this.dataset.deviceId, this.dataset.bindingId, Number(this.dataset.revision))">删除</button></div></div>`;
  }).join('');
}

let deviceDomainBindingSubmitting = false;

export async function createDeviceDomainBinding(deviceId) {
  if (deviceDomainBindingSubmitting) return;
  const input = document.getElementById('deviceDomainBindingInput');
  const panel = document.getElementById('deviceDomainBindings');
  const typeEl = document.getElementById('deviceDomainBindingType');
  const targetInput = document.getElementById('deviceDomainBindingTargetInput');
  const proxiedInput = document.getElementById('deviceDomainBindingProxied');
  const fqdn = input?.value.trim(); if (!fqdn) return;
  const recordType = (typeEl?.value || 'AAAA').toUpperCase();
  const targetFqdn = recordType === 'CNAME' ? (targetInput?.value.trim() || '') : '';
  if (recordType === 'CNAME' && !targetFqdn) {
    showToast('请输入 CNAME 目标域名', 'error');
    return;
  }
  const proxied = recordType === 'CNAME' ? Boolean(proxiedInput?.checked) : false;

  deviceDomainBindingSubmitting = true;
  try {
    const preflightBody = recordType === 'CNAME'
      ? { fqdn, record_type: 'CNAME', target_fqdn: targetFqdn }
      : { fqdn };
    const preflightResponse = await apiFetch(`${state.serverHost}/api/v1/devices/${encodeURIComponent(deviceId)}/domain-bindings/preflight`, {method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify(preflightBody)});
    const preflight = await preflightResponse.json();
    if (!preflightResponse.ok || !preflight.available) {
      showToast(preflight?.error === 'invalid_cname' ? 'CNAME 配置无效（禁止根域名、自指或环路）' : '域名预检失败或已被占用', 'error');
      await loadDeviceDomainBindings(deviceId);
      return;
    }
    const existingPrompt = preflight.requires_type_replacement
      ? `预检通过：${preflight.fqdn}\n检测到 Cloudflare 当前存在 ${preflight.record?.record_type || 'AAAA'} 记录（${preflight.record?.content || preflight.record?.ipv6 || ''}），启用后将删除旧记录并创建 CNAME -> ${preflight.target_fqdn || targetFqdn}。是否标记为接管已有记录？`
      : `预检通过：${preflight.fqdn}\n该域名是否已有需要迁移的 DNS 记录？`;
    const existingRecord = confirm(existingPrompt);
    if (!confirm(`确认保存 ${preflight.fqdn}？保存不会立即写入 DNS。`)) return;
    const createBody = {
      fqdn: preflight.fqdn,
      expected_revision: Number(panel?.dataset.revision || 0),
      existing_record: existingRecord
    };
    if (recordType === 'CNAME') {
      createBody.record_type = 'CNAME';
      createBody.target_fqdn = preflight.target_fqdn || targetFqdn;
      createBody.proxied = proxied;
    }
    const response = await apiFetch(`${state.serverHost}/api/v1/devices/${encodeURIComponent(deviceId)}/domain-bindings`, {method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify(createBody)});
    if (!response.ok) {
      let message = '保存设备域名失败';
      try {
        const errData = await response.json();
        if (errData.code === 'fqdn_already_exists') {
          message = '域名已被占用或已存在，请检查列表';
        } else if (errData.error === 'invalid_cname') {
          message = 'CNAME 配置无效（禁止根域名、自指或环路）';
        } else if (errData.error) {
          message = errData.error;
        }
      } catch (_) {}
      showToast(message, 'error');
      await loadDeviceDomainBindings(deviceId);
      return;
    }
    input.value = '';
    await loadDeviceDomainBindings(deviceId);
  } catch (error) {
    showToast(error.message || '网络异常，保存设备域名失败', 'error');
    await loadDeviceDomainBindings(deviceId);
  } finally {
    deviceDomainBindingSubmitting = false;
  }
}

export async function enableDeviceDomainBinding(deviceId, bindingId, revision) {
  if (!confirm('确认 ddns-go 或其他发布者已停止管理该域名，并由 HomeAgent 接管？')) return;
  const response = await apiFetch(`${state.serverHost}/api/v1/devices/${encodeURIComponent(deviceId)}/domain-bindings/${encodeURIComponent(bindingId)}/enable`, {method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({expected_revision:revision, publisher_disabled_confirmed:true})});
  if (!response.ok) { showToast(await domainBindingError(response, '启用域名失败'), 'error'); return; }
  await loadDeviceDomainBindings(deviceId);
}

export async function disableDeviceDomainBinding(deviceId, bindingId, revision) {
  if (!confirm('禁用后 HomeAgent 将停止调和，但 DNS AAAA 不会自动删除。确认继续？')) return;
  const response = await apiFetch(`${state.serverHost}/api/v1/devices/${encodeURIComponent(deviceId)}/domain-bindings/${encodeURIComponent(bindingId)}/disable`, {method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({expected_revision:revision})});
  if (!response.ok) { showToast(await domainBindingError(response, '禁用域名失败'), 'error'); return; }
  await loadDeviceDomainBindings(deviceId);
}

export async function deleteDeviceDomainBinding(deviceId, bindingId, revision) {
  if (!confirm('删除绑定不会删除 Cloudflare DNS AAAA 记录，并将释放该域名供重新绑定。确认继续？')) return;
  const response = await apiFetch(`${state.serverHost}/api/v1/devices/${encodeURIComponent(deviceId)}/domain-bindings/${encodeURIComponent(bindingId)}`, {method:'DELETE', headers:{'Content-Type':'application/json'}, body:JSON.stringify({expected_revision:revision})});
  if (!response.ok) { showToast(await domainBindingError(response, '删除域名绑定失败'), 'error'); return; }
  await loadDeviceDomainBindings(deviceId);
}

async function domainBindingError(response, fallback) {
  try {
    const data = await response.json();
    return data.error || fallback;
  } catch (_) {
    return fallback;
  }
}

// 暴露给全局 window 供 HTML inline 事件调用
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
  window.saveSSHPort = saveSSHPort;
  window.copySSHCommand = copySSHCommand;
	window.loadDeviceDomainBindings = loadDeviceDomainBindings;
	window.toggleDeviceDomainBindingType = toggleDeviceDomainBindingType;
	window.createDeviceDomainBinding = createDeviceDomainBinding;
	window.enableDeviceDomainBinding = enableDeviceDomainBinding;
	window.disableDeviceDomainBinding = disableDeviceDomainBinding;
	window.deleteDeviceDomainBinding = deleteDeviceDomainBinding;
	window.loadDeviceDetailGrants = loadDeviceDetailGrants;
}
