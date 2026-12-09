import { state } from './state.js';
import { apiFetch, setAuthFailureHandler } from './api.js';
import { showToast, addLog } from './utils.js';
import { requestOpenModal, requestCloseModal, registerModalCloseHook, closeAllDropdowns } from './modals.js';
import { resetOnboardingWatch } from './onboarding.js';

export function showLoginOverlay() {
  const loginOverlay = document.getElementById('loginOverlay');
  const sidebarTokenStatus = document.getElementById('sidebarTokenStatus');
  if (loginOverlay) loginOverlay.classList.remove('hidden');
  if (sidebarTokenStatus) {
    sidebarTokenStatus.innerText = '未登录';
    sidebarTokenStatus.className = 'font-mono text-amber';
  }
}

export function hideLoginOverlay() {
  const loginOverlay = document.getElementById('loginOverlay');
  const loginError = document.getElementById('loginError');
  if (loginOverlay) loginOverlay.classList.add('hidden');
  if (loginError) {
    loginError.classList.add('hidden');
    loginError.innerText = '';
  }
}

export function showLoginError(msg) {
  const loginError = document.getElementById('loginError');
  if (loginError) {
    loginError.innerText = msg;
    loginError.classList.remove('hidden');
  }
}

export function updateRBACVisibility() {
  const isOwner = state.currentUser && state.currentUser.role === 'owner';
  const isViewer = state.currentUser && state.currentUser.role === 'viewer';

  // 1. 用户管理与 GitHub 集成入口仅对 Owner 可见
  for (const tabId of ['settingsTabUsers', 'settingsTabGithub']) {
    const tabEl = document.getElementById(tabId);
    if (tabEl?.classList) {
      if (isOwner) tabEl.classList.remove('hidden');
      else tabEl.classList.add('hidden');
    }
  }

  for (const secId of ['settingsSecUsers', 'settingsSecGithub']) {
    const secEl = document.getElementById(secId);
    if (secEl?.classList) {
      if (isOwner) {
        secEl.classList.remove('hidden');
      } else {
        secEl.classList.remove('active');
        secEl.classList.add('hidden');
      }
    }
  }

  const domainReadonlyHint = document.getElementById('serverDomainBindingsReadonlyHint');
  if (domainReadonlyHint?.classList) {
    if (isOwner) domainReadonlyHint.classList.add('hidden');
    else domainReadonlyHint.classList.remove('hidden');
  }
  const domainCreateForm = document.getElementById('serverDomainBindingCreateForm');
  if (domainCreateForm?.classList) {
    if (isOwner) domainCreateForm.classList.remove('hidden');
    else domainCreateForm.classList.add('hidden');
  }
  for (const fieldId of [
    'serverDomainBindingType',
    'serverDomainBindingInput',
    'serverDomainBindingTargetInput',
    'serverDomainBindingProxied',
    'serverDomainBindingExistingRecord',
    'btnCreateServerDomainBinding'
  ]) {
    const fieldEl = document.getElementById(fieldId);
    if (fieldEl) {
      fieldEl.disabled = !isOwner;
    }
  }

  // 2. 角色 Badge 标签展示
  const adminRoleBadge = document.getElementById('adminRoleBadge');
  if (adminRoleBadge && state.currentUser) {
    const roleTextMap = { owner: '所有者', admin: '管理员', viewer: '只读访客' };
    const roleTitleMap = { owner: 'Owner', admin: 'Admin', viewer: 'Viewer' };
    adminRoleBadge.innerText = roleTextMap[state.currentUser.role] || state.currentUser.role;
    adminRoleBadge.title = roleTitleMap[state.currentUser.role] || state.currentUser.role || '';
    adminRoleBadge.className = 'role-badge role-' + (state.currentUser.role || 'owner');
  }

  // 3. 只读访客 (Viewer) 隐藏危险操作按钮（保留个人修改密码 #savePasswordBtn）
  const writeActionSelectors = [
    '#batchActionsToggleBtn',
    '#btnUpgradeAll',
    '#btnSyncAll',
    '#btnRefreshClaimToken',
    '#settingsSaveBtn',
    '#settingsClearBtn'
  ];
  writeActionSelectors.forEach(sel => {
    const el = document.querySelector(sel);
    if (el) {
      if (isViewer) {
        el.classList.add('hidden-viewer');
        el.setAttribute('disabled', 'true');
      } else {
        el.classList.remove('hidden-viewer');
        el.removeAttribute('disabled');
      }
    }
  });
}

function bumpAuthEpoch() {
  state.authEpoch = (state.authEpoch || 0) + 1;
}

function syncUserMenuDisplay(username) {
  const displayName = (username || 'admin').trim() || 'admin';
  const adminUsernameDisplay = document.getElementById('adminUsernameDisplay');
  const userMenuUsername = document.getElementById('userMenuUsername');
  const userAvatarInitial = document.getElementById('userAvatarInitial');
  if (adminUsernameDisplay) adminUsernameDisplay.innerText = displayName;
  if (userMenuUsername) userMenuUsername.innerText = displayName;
  if (userAvatarInitial) userAvatarInitial.innerText = displayName.slice(0, 1).toUpperCase();
}

export async function checkAuthStatus() {
  const sidebarTokenStatus = document.getElementById('sidebarTokenStatus');
  try {
    const res = await fetch(`${state.serverHost}/api/v1/auth/me`, { credentials: 'same-origin' });
    if (res.ok) {
      const data = await res.json();
      bumpAuthEpoch();
      state.isAuthenticated = true;
      state.currentUser = {
        id: data.user_id || '',
        username: data.username || 'admin',
        role: data.role || 'owner',
        permissions: data.permissions || []
      };
      if (data.public_url) {
        state.publicUrl = data.public_url;
      }
      hideLoginOverlay();
      if (data.username) {
        syncUserMenuDisplay(data.username);
      }
      if (sidebarTokenStatus) {
        sidebarTokenStatus.innerText = '已登录';
        sidebarTokenStatus.className = 'font-mono text-emerald';
      }
      updateRBACVisibility();
      return true;
    }
  } catch (e) {
    console.warn('Check auth status failed:', e);
  }
  bumpAuthEpoch();
  state.isAuthenticated = false;
  showLoginOverlay();
  return false;
}

export async function handleLogin(e, onLoginSuccess) {
  if (e) e.preventDefault();
  const loginUsername = document.getElementById('loginUsername');
  const loginPassword = document.getElementById('loginPassword');
  const loginRememberMe = document.getElementById('loginRememberMe');
  const loginSubmitBtn = document.getElementById('loginSubmitBtn');
  const sidebarTokenStatus = document.getElementById('sidebarTokenStatus');

  const username = loginUsername ? loginUsername.value.trim() : '';
  const password = loginPassword ? loginPassword.value : '';
  const rememberMe = loginRememberMe ? loginRememberMe.checked : true;

  if (!username || !password) {
    showLoginError('请输入账号和密码');
    return;
  }

  if (loginSubmitBtn) {
    loginSubmitBtn.disabled = true;
    loginSubmitBtn.innerText = '正在登入...';
  }

  try {
    const res = await fetch(`${state.serverHost}/api/v1/auth/login`, {
      method: 'POST',
      credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ username, password, remember_me: rememberMe })
    });

    if (!res.ok) {
      let errText = '登录失败，请检查账号密码';
      try {
        const errJson = await res.json();
        if (errJson.error) errText = errJson.error;
      } catch (_) {}
      showLoginError(errText);
      return;
    }

    const data = await res.json();
    bumpAuthEpoch();
    state.isAuthenticated = true;
    if (data.user) {
      state.currentUser = {
        id: data.user.id || '',
        username: data.user.username || username,
        role: data.user.role || 'owner',
        permissions: []
      };
    }
    try {
      const meRes = await fetch(`${state.serverHost}/api/v1/auth/me`, { credentials: 'same-origin' });
      if (meRes.ok) {
        const meData = await meRes.json();
        if (meData) {
          state.currentUser = {
            id: meData.user_id || state.currentUser.id || '',
            username: meData.username || state.currentUser.username || username,
            role: meData.role || state.currentUser.role || 'owner',
            permissions: meData.permissions || []
          };
          if (meData.public_url) {
            state.publicUrl = meData.public_url;
          }
        }
      }
    } catch (_) {}
    hideLoginOverlay();
    syncUserMenuDisplay((data.user && data.user.username) || username);
    if (sidebarTokenStatus) {
      sidebarTokenStatus.innerText = '已登录';
      sidebarTokenStatus.className = 'font-mono text-emerald';
    }
    updateRBACVisibility();
    showToast('登录成功', 'success');
    addLog('success', `用户 [${username}] 成功登入控制台`);
    if (onLoginSuccess) {
      await onLoginSuccess();
    }
  } catch (err) {
    showLoginError(`登录异常: ${err.message}`);
  } finally {
    if (loginSubmitBtn) {
      loginSubmitBtn.disabled = false;
      loginSubmitBtn.innerText = '登入控制台';
    }
  }
}

export async function handleLogout() {
  closeAllDropdowns();
  bumpAuthEpoch();
  state.claimTokenRequestSeq = (state.claimTokenRequestSeq || 0) + 1;
  try {
    await fetch(`${state.serverHost}/api/v1/auth/logout`, {
      method: 'POST',
      credentials: 'same-origin'
    });
  } catch (_) {}
  bumpAuthEpoch();
  state.claimTokenRequestSeq = (state.claimTokenRequestSeq || 0) + 1;
  state.isAuthenticated = false;
  state.currentUser = { id: '', username: '', role: '', permissions: [] };
  state.devices = [];
  state.devicesLoaded = false;
  state.dashboardOnboardingExpanded = false;
  state.usersList = [];
  state.recentCommands = [];
  state.currentClaimToken = '';
  state.claimTokenExpiresAt = null;
  resetOnboardingWatch();
  state.latestGitHubData = null;
  state.lastDetailFingerprint = '';
  state.currentDetailDeviceId = '';
  if (state.claimCountdownTimer) {
    clearInterval(state.claimCountdownTimer);
    state.claimCountdownTimer = null;
  }
  if (typeof document !== 'undefined' && typeof document.getElementById === 'function') {
    for (const id of ['usersTableBody', 'filesTableBody', 'deviceContainer', 'deviceDetailContainer', 'commandsTableBody']) {
      const el = document.getElementById(id);
      if (el) el.innerHTML = '';
    }
    const countdown = document.getElementById('claimTokenCountdown');
    if (countdown) countdown.textContent = '';
    const previewCode = document.getElementById('dashboardInstallPreviewCode');
    if (previewCode) previewCode.innerText = '正在生成安装命令...';
    const commandWrap = document.getElementById('dashboardOnboardingCommandWrap');
    commandWrap?.classList?.add('hidden');
    const installCode = document.getElementById('installCommandCode');
    if (installCode) installCode.innerText = '';
    for (const secId of ['settingsSecUsers', 'settingsSecGithub']) {
      const secEl = document.getElementById(secId);
      if (secEl?.classList) {
        secEl.classList.remove('active');
        secEl.classList.add('hidden');
      }
    }
    for (const tabId of ['settingsTabUsers', 'settingsTabGithub']) {
      const tabEl = document.getElementById(tabId);
      tabEl?.classList?.add('hidden');
    }
  }
  showLoginOverlay();
  showToast('已安全登出', 'info');
  addLog('info', '用户已退出登录');
}

export async function handleChangePassword(e) {
  if (e) e.preventDefault();
  const oldPasswordInput = document.getElementById('oldPasswordInput');
  const newPasswordInput = document.getElementById('newPasswordInput');
  const confirmPasswordInput = document.getElementById('confirmPasswordInput');
  const changePasswordAlert = document.getElementById('changePasswordAlert');
  const savePasswordBtn = document.getElementById('savePasswordBtn');
  const changePasswordForm = document.getElementById('changePasswordForm');

  if (!oldPasswordInput || !newPasswordInput || !confirmPasswordInput) return;

  const oldPass = oldPasswordInput.value;
  const newPass = newPasswordInput.value;
  const confirmPass = confirmPasswordInput.value;

  if (changePasswordAlert) {
    changePasswordAlert.classList.add('hidden');
    changePasswordAlert.innerText = '';
  }

  if (!oldPass || !newPass) {
    showChangePasswordError('请输入当前旧密码和新密码');
    return;
  }

  if (newPass.length < 6) {
    showChangePasswordError('新密码长度不能少于 6 位');
    return;
  }

  if (newPass !== confirmPass) {
    showChangePasswordError('两次输入的新密码不一致，请检查');
    return;
  }

  if (savePasswordBtn) savePasswordBtn.disabled = true;

  try {
    const resp = await apiFetch(`${state.serverHost}/api/v1/auth/password`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        old_password: oldPass,
        new_password: newPass
      })
    });

    const data = await resp.json();
    if (!resp.ok || !data.success) {
      showChangePasswordError(data.message || '修改密码失败，请检查旧密码是否正确');
      return;
    }

    showToast('登录密码修改成功', 'success');
    addLog('success', '用户登录密码已成功更新');
    closeChangePasswordModal();
  } catch (err) {
    showChangePasswordError(err.message || '网络通信异常，请重试');
  } finally {
    if (savePasswordBtn) savePasswordBtn.disabled = false;
  }
}

export function openChangePasswordModal(triggerEl) {
  closeAllDropdowns();
  if (!requestOpenModal('changePasswordModal', triggerEl)) return;
  const alert = document.getElementById('changePasswordAlert');
  const form = document.getElementById('changePasswordForm');
  if (alert) {
    alert.classList.add('hidden');
    alert.innerText = '';
  }
  if (form) form.reset();
  const oldPass = document.getElementById('oldPasswordInput');
  if (oldPass) oldPass.focus();
}

export function closeChangePasswordModal() {
  const alert = document.getElementById('changePasswordAlert');
  const form = document.getElementById('changePasswordForm');
  if (alert) {
    alert.classList.add('hidden');
    alert.innerText = '';
  }
  if (form) form.reset();
  requestCloseModal('changePasswordModal');
}

registerModalCloseHook('changePasswordModal', closeChangePasswordModal);

export function showChangePasswordError(msg) {
  const changePasswordAlert = document.getElementById('changePasswordAlert');
  if (changePasswordAlert) {
    changePasswordAlert.innerText = msg;
    changePasswordAlert.classList.remove('hidden');
  }
}

if (typeof window !== 'undefined') {
  window.openChangePasswordModal = openChangePasswordModal;
  window.closeChangePasswordModal = closeChangePasswordModal;
}

setAuthFailureHandler(showLoginOverlay);
