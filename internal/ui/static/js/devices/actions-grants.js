import { state } from '../state.js';
import { apiFetch } from '../api.js';
import { showToast, addLog, escapeHTML } from '../utils.js';
import { requestOpenModal, requestCloseModal, registerModalCloseHook } from '../modals.js';
import { openConfirmModal } from '../confirm-modal.js';
import { fetchDevices } from './actions.js';
import { renderDevices } from './render.js';

let deviceDetailGrantsSeq = 0;

export async function openDeviceShareModal(deviceId, hostname, triggerEl) {
  if (!requestOpenModal('deviceShareModal', triggerEl)) return;
  state.currentShareDeviceId = deviceId;
  const title = document.getElementById('shareModalDeviceTitle');
  const userSelect = document.getElementById('shareTargetUserSelect');
  const alert = document.getElementById('shareModalAlert');

  if (alert) {
    alert.classList.add('hidden');
    alert.innerText = '';
  }
  if (title) title.innerText = `${hostname || deviceId} (${deviceId})`;

  // 拉取现有用户列表以填充选择框
  if (userSelect) {
    userSelect.innerHTML = `<option value="">正在加载用户列表...</option>`;
    try {
      const uRes = await apiFetch(`${state.serverHost}/api/v1/users`);
      if (state.currentShareDeviceId !== deviceId) return;
      if (uRes.ok) {
        const uData = await uRes.json();
        if (state.currentShareDeviceId !== deviceId) return;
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
      if (state.currentShareDeviceId !== deviceId) return;
      userSelect.innerHTML = `<option value="">无法加载用户列表</option>`;
    }
  }

  if (state.currentShareDeviceId !== deviceId) return;
  await refreshDeviceGrants(deviceId);
}

export function closeDeviceShareModal() {
  state.currentShareDeviceId = '';
  requestCloseModal('deviceShareModal');
}

registerModalCloseHook('deviceShareModal', closeDeviceShareModal);

async function refreshDeviceGrants(deviceId) {
  const container = document.getElementById('deviceGrantsList');
  if (!container) return;
  container.innerHTML = `<div class="text-muted text-xs">正在拉取已授权清单...</div>`;

  try {
    const res = await apiFetch(`${state.serverHost}/api/v1/devices/${deviceId}/grants`);
    if (state.currentShareDeviceId !== deviceId) return;
    if (!res.ok) {
      container.innerHTML = `<div class="text-rose text-xs">获取授权列表失败</div>`;
      return;
    }
    const data = await res.json();
    if (state.currentShareDeviceId !== deviceId) return;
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

    showToast('设备共享授权已成功下发', 'success');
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
  const confirmed = await openConfirmModal({
    title: '撤销设备访问授权',
    message: `确认撤销用户 [${userId}] 对该设备的访问授权？`,
    confirmText: '确认撤销',
    tone: 'danger'
  });
  if (!confirmed) return;

  try {
    const res = await apiFetch(`${state.serverHost}/api/v1/devices/${deviceId}/grants/${userId}`, {
      method: 'DELETE'
    });
    if (!res.ok) {
      showToast('撤销授权失败', 'error');
      return;
    }
    showToast('已撤销该用户的设备访问授权', 'success');
    await refreshDeviceGrants(deviceId);
  } catch (err) {
    showToast(`撤销异常: ${err.message}`, 'error');
  }
}

export async function openDeviceTransferModal(deviceId, hostname, triggerEl) {
  if (!requestOpenModal('deviceTransferModal', triggerEl)) return;
  state.currentTransferDeviceId = deviceId;
  const title = document.getElementById('transferModalDeviceTitle');
  const userSelect = document.getElementById('transferNewOwnerSelect');
  const alert = document.getElementById('transferModalAlert');

  if (title) title.innerText = `${hostname || deviceId} (${deviceId})`;
  if (alert) {
    alert.classList.add('hidden');
    alert.innerText = '';
  }

  if (userSelect) {
    userSelect.innerHTML = `<option value="">正在加载用户列表...</option>`;
    try {
      const uRes = await apiFetch(`${state.serverHost}/api/v1/users`);
      if (state.currentTransferDeviceId !== deviceId) return;
      if (uRes.ok) {
        const uData = await uRes.json();
        if (state.currentTransferDeviceId !== deviceId) return;
        const users = uData.users || [];
        userSelect.innerHTML = `<option value="">请选择新所有者...</option>` +
          users.map(u => `<option value="${escapeHTML(u.id)}">${escapeHTML(u.username)} (${u.role})</option>`).join('');
      }
    } catch (_) {
      if (state.currentTransferDeviceId !== deviceId) return;
      userSelect.innerHTML = `<option value="">无法加载用户列表</option>`;
    }
  }
}

export function closeDeviceTransferModal() {
  state.currentTransferDeviceId = '';
  requestCloseModal('deviceTransferModal');
}

registerModalCloseHook('deviceTransferModal', closeDeviceTransferModal);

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

  const confirmed = await openConfirmModal({
    title: '转移设备所有权',
    message: `确认将设备所有权转移给用户 [${newOwnerId}]？`,
    detail: '转移后原所有者将默认失去该设备的管理权限。',
    confirmText: '确认转移',
    tone: 'danger'
  });
  if (!confirmed) return;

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
    showToast('设备所有权已成功转移', 'success');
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
      <div class="shared-user-row">
        <span class="font-mono text-xs">${escapeHTML(g.username || g.user_id)}</span>
        <span class="badge badge-secondary font-sm">${escapeHTML(levelTextMap[g.level] || g.level || 'read')}</span>
      </div>
    `).join('')}</div>`;
  } catch (err) {
    if (reqSeq !== deviceDetailGrantsSeq || container.dataset?.deviceId !== deviceId) return;
    container.innerHTML = `<p class="text-muted font-sm">加载共享授权失败: ${escapeHTML(err.message)}</p>`;
  }
}

