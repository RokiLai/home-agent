import { state } from '../state.js';
import { apiFetch } from '../api.js';
import { showToast, copyToClipboard, addLog, filterAndClassifyIPs } from '../utils.js';
import { handleToggleGitHubSync, fetchGitHubStatus } from '../github.js';
import { openRenameModal, openIpModal, closeAllDropdowns } from '../modals.js';
import { renderDevices } from './render.js';
import { commandHeaders } from './actions-shared.js';
import { fetchDevices, shutdownDevice, wakeDevice, syncDevice, deleteDevice } from './actions.js';
import { upgradeDevice } from './actions-upgrade.js';
import { openHealthModal, closeHealthModal } from './actions-health.js';
import { openDeviceShareModal, openDeviceTransferModal } from './actions-grants.js';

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

