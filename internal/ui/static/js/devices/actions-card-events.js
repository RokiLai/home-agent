import { state } from '../state.js';
import { apiFetch } from '../api.js';
import { showToast, copyToClipboard, addLog, filterAndClassifyIPs } from '../utils.js';
import { handleToggleGitHubSync, fetchGitHubStatus } from '../github.js';
import { openRenameModal, openIpModal, closeAllDropdowns } from '../modals.js';
import { openConfirmModal } from '../confirm-modal.js';
import { renderDevices } from './render.js';
import { commandHeaders, resolveDeviceConfirmTarget } from './actions-shared.js';
import { fetchDevices, shutdownDevice, wakeDevice, syncDevice, deleteDevice } from './actions.js';
import { upgradeDevice } from './actions-upgrade.js';
import { openHealthModal, closeHealthModal } from './actions-health.js';
import { openDeviceShareModal, openDeviceTransferModal } from './actions-grants.js';
import { bindCopyChipKeyboard } from '../a11y.js';

function positionDeviceDropdown(menu, triggerBtn) {
  if (!menu) return;
  menu.classList?.remove('open-down');
  if (menu.style) menu.style.maxHeight = '';
  if (typeof triggerBtn?.getBoundingClientRect !== 'function' || typeof window === 'undefined') return;
  const rect = triggerBtn.getBoundingClientRect();
  const viewportHeight = window.innerHeight || 0;
  if (!viewportHeight) return;
  const spaceAbove = Math.max(0, rect.top - 20);
  const spaceBelow = Math.max(0, viewportHeight - rect.bottom - 20);
  const naturalHeight = Math.min(400, menu.scrollHeight || 360);
  const openDown = spaceAbove < naturalHeight && spaceBelow > spaceAbove;
  menu.classList?.toggle('open-down', openDown);
  const available = openDown ? spaceBelow : spaceAbove;
  if (menu.style && available > 0) {
    menu.style.maxHeight = `${Math.max(120, Math.floor(Math.min(400, available)))}px`;
  }
}

export function attachDeviceCardEvents() {
  // Rename buttons
  document.querySelectorAll('.btn-rename-device').forEach(btn => {
    btn.addEventListener('click', (e) => {
      e.stopPropagation();
      closeAllDropdowns();
      openRenameModal(btn.dataset.id, btn.dataset.hostname, btn.dataset.alias, btn.dataset.mac, btn);
    });
  });

  // Copy IP chips
  document.querySelectorAll('.btn-copy-ip').forEach(chip => {
    chip.addEventListener('click', (e) => {
      e.stopPropagation();
      copyToClipboard(chip.dataset.ip, chip.dataset.copyMsg || 'IP 已复制');
    });
  });
  bindCopyChipKeyboard(document);

  // View all IPs
  document.querySelectorAll('.btn-view-ips').forEach(btn => {
    btn.addEventListener('click', (e) => {
      e.stopPropagation();
      const targetDevice = state.devices.find(item => item.id === btn.dataset.id);
      if (!targetDevice) return;
      const { ipv4, ipv6 } = filterAndClassifyIPs(targetDevice.addresses);
      openIpModal(targetDevice.hostname || targetDevice.id, btn.dataset.type, btn.dataset.type === 'IPv4' ? ipv4 : ipv6, btn);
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
    btn.addEventListener('click', (e) => {
      if (btn.classList.contains('dropdown-item')) {
        e.stopPropagation();
        closeAllDropdowns();
      }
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
        positionDeviceDropdown(menu, btn);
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

  // Menu View detail link
  document.querySelectorAll('.btn-view-detail').forEach(link => {
    link.addEventListener('click', () => {
      closeAllDropdowns();
    });
  });

  // Menu Delete single device
  document.querySelectorAll('.btn-menu-del').forEach(btn => {
    btn.addEventListener('click', (e) => {
      e.stopPropagation();
      closeAllDropdowns();
      deleteDevice(btn.dataset.id, btn.dataset.hostname, btn.dataset.alias || '', btn);
    });
  });

  // Menu Share device
  document.querySelectorAll('.btn-share-device').forEach(btn => {
    btn.addEventListener('click', (e) => {
      e.stopPropagation();
      closeAllDropdowns();
      openDeviceShareModal(btn.dataset.id, btn.dataset.hostname, btn);
    });
  });

  // Menu Transfer device ownership
  document.querySelectorAll('.btn-transfer-device').forEach(btn => {
    btn.addEventListener('click', (e) => {
      e.stopPropagation();
      closeAllDropdowns();
      openDeviceTransferModal(btn.dataset.id, btn.dataset.hostname, btn);
    });
  });

  // GitHub Sync Toggle on Device Cards / Detail View
  bindGitHubSyncCheckboxes(document);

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

  if (state.openDropdownDevID && typeof document.getElementById === 'function') {
    const openMenu = document.getElementById(`dropdown-${state.openDropdownDevID}`);
    const openTrigger = openMenu?.parentElement?.querySelector?.('.btn-more-actions') || null;
    if (openMenu && openTrigger) positionDeviceDropdown(openMenu, openTrigger);
  }
}

export function bindGitHubSyncCheckboxes(root = document) {
  const nodes = typeof root?.querySelectorAll === 'function'
    ? root.querySelectorAll('.gh-sync-check')
    : (typeof document?.querySelectorAll === 'function' ? document.querySelectorAll('.gh-sync-check') : []);
  (nodes || []).forEach(checkbox => {
    if (!checkbox || checkbox.dataset?.ghBound === 'true') return;
    if (checkbox.dataset) checkbox.dataset.ghBound = 'true';
    checkbox.addEventListener?.('change', async (e) => {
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
}

export async function handleDetailShutdown(deviceId, hostname) {
  const { displayName, confirmTarget } = resolveDeviceConfirmTarget(deviceId, hostname);
  const confirmed = await openConfirmModal({
    title: '确认远程关闭设备',
    message: `即将向设备「${displayName}」下发远程关机指令。`,
    detail: '关机后无法通过网络连接该设备，仅支持在同一局域网内通过 WOL 唤醒或物理开机。',
    confirmText: '确认远程关机',
    tone: 'warning',
    requireText: confirmTarget
  });
  if (!confirmed) return;
  try {
    const res = await apiFetch(`${state.serverHost}/api/v1/devices/${encodeURIComponent(deviceId)}/shutdown`, {
      method: 'POST',
      headers: commandHeaders(),
      body: JSON.stringify({ reason: 'web_console_user_action' })
    });
    if (!res.ok) throw new Error(`HTTP ${res.status}`);
    showToast('已下发远程关机指令', 'warn');
    addLog('warn', `设备 [${deviceId}] 关机指令已下发`);
    fetchDevices();
  } catch (err) {
    showToast(`关机失败: ${err.message}`, 'error');
  }
}

export async function handleDetailRemove(deviceId, hostname) {
  const { displayName, confirmTarget } = resolveDeviceConfirmTarget(deviceId, hostname);
  const confirmed = await openConfirmModal({
    title: '确认移除此设备',
    message: `确定要从控制平面永久移除设备「${displayName}」吗？`,
    detail: '该操作不可逆。移除后设备凭据立即失效，如需重新接入必须再次运行安装命令。',
    confirmText: '永久移除设备',
    tone: 'danger',
    requireText: confirmTarget
  });
  if (!confirmed) return;
  try {
    const res = await apiFetch(`${state.serverHost}/api/v1/devices/${encodeURIComponent(deviceId)}`, {
      method: 'DELETE',
      headers: commandHeaders()
    });
    if (!res.ok) throw new Error(`HTTP ${res.status}`);
    showToast('设备已成功移除', 'success');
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
    showToast(`已向设备 [${hostname || deviceId}] 触发配置同步`, 'success');
    fetchDevices();
  } catch (err) {
    showToast(`同步失败: ${err.message}`, 'error');
  }
}

