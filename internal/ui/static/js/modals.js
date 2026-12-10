import { state } from './state.js';
import { apiFetch } from './api.js';
import { escapeHTML, copyToClipboard, showToast, addLog } from './utils.js';

let activeModalId = null;
let lastActiveElement = null;
const modalStack = [];
const modalCloseHooks = new Map();
const STACKABLE_MODAL_IDS = new Set(['confirmActionModal']);

export function registerModalCloseHook(modalId, onClose) {
  if (modalId && typeof onClose === 'function') {
    modalCloseHooks.set(modalId, onClose);
  }
}

export function isAnyModalOpen() {
  return Boolean(activeModalId);
}

export function getActiveModalId() {
  return activeModalId;
}

export function canOpenModal(modalId) {
  if (activeModalId && activeModalId !== modalId) {
    if (STACKABLE_MODAL_IDS.has(modalId)) {
      return true;
    }
    showToast('请先完成或关闭当前操作', 'warn');
    return false;
  }
  return true;
}

export function requestOpenModal(modalId, triggerEl) {
  if (!canOpenModal(modalId)) {
    return false;
  }

  const modal = document.getElementById(modalId);
  if (!modal) return false;

  if (activeModalId && activeModalId !== modalId && STACKABLE_MODAL_IDS.has(modalId)) {
    modalStack.push({ activeModalId, lastActiveElement });
  }
  activeModalId = modalId;
  lastActiveElement = triggerEl || document.activeElement;
  if (document.body && document.body.classList) {
    document.body.classList.add('modal-open');
  }
  modal.classList.remove('hidden');
  return true;
}

export function requestCloseModal(modalId) {
  const targetId = modalId || activeModalId;
  if (!targetId) return;

  const modal = document.getElementById(targetId);
  if (modal) {
    modal.classList.add('hidden');
  }

  if (activeModalId === targetId) {
    const returnFocusEl = lastActiveElement;
    if (modalStack.length > 0) {
      const parent = modalStack.pop();
      activeModalId = parent.activeModalId;
      lastActiveElement = parent.lastActiveElement;
    } else {
      activeModalId = null;
      lastActiveElement = null;
      if (document.body && document.body.classList) {
        document.body.classList.remove('modal-open');
      }
    }

    const hasBodyContains = document.body && typeof document.body.contains === 'function';
    if (returnFocusEl && typeof returnFocusEl.focus === 'function' && (!hasBodyContains || document.body.contains(returnFocusEl))) {
      try {
        returnFocusEl.focus();
      } catch (_) {}
    } else if (!activeModalId) {
      const pageTitle = document.getElementById('currentPageTitle');
      if (pageTitle && typeof pageTitle.focus === 'function') {
        try {
          pageTitle.focus();
        } catch (_) {}
      }
    }
  } else {
    const idx = modalStack.findIndex(item => item.activeModalId === targetId);
    if (idx >= 0) modalStack.splice(idx, 1);
  }
}

export function closeActiveModal() {
  if (!activeModalId) return;
  if (modalCloseHooks.has(activeModalId)) {
    modalCloseHooks.get(activeModalId)();
    return;
  }
  if (activeModalId === 'renameModal') {
    closeRenameModal();
  } else if (activeModalId === 'ipModal') {
    closeIpModal();
  } else {
    requestCloseModal(activeModalId);
  }
}

export function closeAllModals() {
  closeActiveModal();
  [
    'ipModal',
    'renameModal',
    'githubDeviceModal',
    'deviceHealthModal',
    'createUserModal',
    'resetUserPasswordModal',
    'changePasswordModal',
    'deviceShareModal',
    'deviceTransferModal',
    'confirmActionModal'
  ].forEach(id => {
    const el = document.getElementById(id);
    if (el) el.classList.add('hidden');
  });
  state.currentRenameDeviceId = '';
  modalStack.length = 0;
  activeModalId = null;
  if (document.body && document.body.classList) {
    document.body.classList.remove('modal-open');
  }
  lastActiveElement = null;
}

export function bindModalBackdropClose(root = document) {
  if (!root || typeof root.querySelectorAll !== 'function') return;
  root.querySelectorAll('.modal-backdrop').forEach(backdrop => {
    if (!backdrop || typeof backdrop.addEventListener !== 'function') return;
    if (backdrop.dataset?.backdropBound === 'true') return;
    if (backdrop.dataset) {
      backdrop.dataset.backdropBound = 'true';
    }
    backdrop.addEventListener('click', (e) => {
      if (e && e.target === backdrop && activeModalId && activeModalId === backdrop.id) {
        closeActiveModal();
      }
    });
  });
}

export function openRenameModal(deviceId, hostname, alias, mac, triggerEl) {
  if (!requestOpenModal('renameModal', triggerEl)) return;

  state.currentRenameDeviceId = deviceId;
  const renameDeviceInfo = document.getElementById('renameDeviceInfo');
  const renameDeviceMac = document.getElementById('renameDeviceMac');
  const deviceAliasInput = document.getElementById('deviceAliasInput');

  if (renameDeviceInfo) {
    renameDeviceInfo.innerText = `${hostname} (${deviceId})`;
  }
  if (renameDeviceMac) {
    renameDeviceMac.innerText = mac || '未上报';
  }
  if (deviceAliasInput) {
    deviceAliasInput.value = alias || '';
    setTimeout(() => {
      if (deviceAliasInput) deviceAliasInput.focus();
    }, 50);
  }
}

export function closeRenameModal() {
  state.currentRenameDeviceId = '';
  requestCloseModal('renameModal');
}

export async function saveRenameDevice(onSaved) {
  if (!state.currentRenameDeviceId) return;
  const deviceAliasInput = document.getElementById('deviceAliasInput');
  const saveRenameBtn = document.getElementById('saveRenameBtn');
  const newAlias = deviceAliasInput ? deviceAliasInput.value.trim() : '';

  if (saveRenameBtn) {
    saveRenameBtn.disabled = true;
    saveRenameBtn.innerText = '保存中...';
  }

  try {
    const res = await apiFetch(`${state.serverHost}/api/v1/devices/${encodeURIComponent(state.currentRenameDeviceId)}`, {
      method: 'PATCH',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ alias: newAlias })
    });

    if (!res.ok) {
      const errText = await res.text();
      throw new Error(errText || `HTTP ${res.status}`);
    }

    showToast(newAlias ? `已设置别名为 "${newAlias}"` : '已清空设备别名', 'success');
    addLog('success', `更新设备 [${state.currentRenameDeviceId}] 备注名: ${newAlias || '(无)'}`);
    closeRenameModal();
    if (onSaved) {
      await onSaved();
    }
  } catch (err) {
    console.error('Failed to update device alias:', err);
    showToast(`保存失败: ${err.message}`, 'error');
    addLog('warn', `更新设备备注失败: ${err.message}`);
  } finally {
    if (saveRenameBtn) {
      saveRenameBtn.disabled = false;
      saveRenameBtn.innerText = '保存配置';
    }
  }
}

export function openIpModal(host, ipType, ips, triggerEl) {
  if (!requestOpenModal('ipModal', triggerEl)) return;

  const ipModalTitle = document.getElementById('ipModalTitle');
  const ipModalDesc = document.getElementById('ipModalDesc');
  const ipModalList = document.getElementById('ipModalList');

  if (ipModalTitle) ipModalTitle.innerText = `${host} - ${ipType} 地址列表`;
  if (ipModalDesc) ipModalDesc.innerText = `该设备上报的全部 ${ipType} 地址，点击即可一键复制：`;
  if (ipModalList) {
    ipModalList.innerHTML = '';
    ips.forEach(ip => {
      const item = document.createElement('div');
      item.className = 'ip-modal-item';
      item.innerHTML = `
        <span class="ip-modal-text">${escapeHTML(ip)}</span>
        <button class="btn btn-copy btn-copy-shrink0">复制</button>
      `;
      item.querySelector('.btn-copy').addEventListener('click', () => {
        copyToClipboard(ip, `${ipType} 地址已复制`);
      });
      ipModalList.appendChild(item);
    });
  }
}

export function closeIpModal() {
  requestCloseModal('ipModal');
}

export function closeAllDropdowns(options = {}) {
  state.openDropdownDevID = null;
  if (typeof document === 'undefined' || typeof document.querySelectorAll !== 'function') return;
  const activeTrigger = options?.restoreFocus && typeof document.querySelector === 'function'
    ? document.querySelector('.btn-more-actions[aria-expanded="true"], #userMenuToggleBtn[aria-expanded="true"], #batchActionsToggleBtn[aria-expanded="true"]')
    : null;
  document.querySelectorAll('.device-dropdown-menu.is-open, .header-dropdown-menu.is-open').forEach(menu => {
    menu.classList.remove('is-open', 'open-down');
    if (menu.style) menu.style.maxHeight = '';
  });
  document.querySelectorAll('.btn-more-actions[aria-expanded="true"], #userMenuToggleBtn[aria-expanded="true"], #batchActionsToggleBtn[aria-expanded="true"]').forEach(btn => {
    btn.setAttribute('aria-expanded', 'false');
  });
  if (options?.restoreFocus && activeTrigger && typeof activeTrigger.focus === 'function') {
    activeTrigger.focus();
  }
}
