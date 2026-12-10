import { startPolling } from './polling.js';
import { initFileAccessTokens } from './file-access-tokens.js';
import { state } from './state.js';
import { showToast, spinRefresh, copyToClipboard } from './utils.js';
import { setupRouter } from './router.js';
import { initTheme } from './theme.js';
import { checkAuthStatus, handleLogin, handleLogout, handleChangePassword } from './auth.js';
import { fetchOrRefreshClaimToken, updateInstallCommand, ensureInstallCommandReady } from './onboarding.js';
import { initSettingsForm, refreshSettingsData, saveSettingsForm, clearSettingsToken, switchSettingsSection } from './settings.js';
import { closeRenameModal, saveRenameDevice, closeIpModal, closeAllDropdowns, closeActiveModal, bindModalBackdropClose, isAnyModalOpen } from './modals.js';
import { fetchGitHubStatus, startGitHubDeviceFlow, closeGithubDeviceModal, handleDisconnectGitHub } from './github.js';
import { fetchDevices, handleSyncAll, handleUpgradeAll } from './devices/actions.js';
import { renderDevices, renderDeviceDetailView, refreshRelativeTimeElements } from './devices/render.js';
import { fetchCommands, setCommandsUpdatedListener } from './commands.js';
import { fetchUsersList } from './users.js';
import { fetchFiles, initFileShare, loadFileSettings } from './files.js';
import { syncTablistSelection, bindTablistKeyboardNav } from './a11y.js';

let polling;
let relativeTimeTimer = null;

export function bindEventListeners() {
  initFileAccessTokens();
  initFileShare();

  const loginForm = document.getElementById('loginForm');
  const btnLogout = document.getElementById('btnLogout');

  const btnSyncAll = document.getElementById('btnSyncAll');
  const btnUpgradeAll = document.getElementById('btnUpgradeAll');
  const btnExportSSHConfig = document.getElementById('btnExportSSHConfig');
  const refreshBtn = document.getElementById('refreshBtn');

  const searchInput = document.getElementById('deviceSearchInput');
  const deviceSortSelect = document.getElementById('deviceSortSelect');
  const viewToggleBtns = document.querySelectorAll('#deviceViewToggle .view-toggle-btn');
  const filterPills = document.querySelectorAll('#deviceFilterPills .filter-pill');
  const tabBtns = document.querySelectorAll('.tab-btn');
  const btnRefreshClaimToken = document.getElementById('btnRefreshClaimToken');

  const copyCommandBtn = document.getElementById('copyCommandBtn');
  const installCode = document.getElementById('installCommandCode');

  const settingsSaveBtn = document.getElementById('settingsSaveBtn');
  const settingsClearBtn = document.getElementById('settingsClearBtn');
  const changePasswordForm = document.getElementById('changePasswordForm');

  const btnGithubLogin = document.getElementById('btnGithubLogin');
  const btnGithubDisconnect = document.getElementById('btnGithubDisconnect');
  const copyGithubUserCodeBtn = document.getElementById('copyGithubUserCodeBtn');
  const githubUserCodeDisplay = document.getElementById('githubUserCodeDisplay');
  const closeGithubDeviceModalBtn = document.getElementById('closeGithubDeviceModalBtn');
  const cancelGithubDeviceModalBtn = document.getElementById('cancelGithubDeviceModalBtn');

  const closeIpModalBtn = document.getElementById('closeIpModalBtn');
  const doneIpModalBtn = document.getElementById('doneIpModalBtn');

  const closeRenameModalBtn = document.getElementById('closeRenameModalBtn');
  const cancelRenameModalBtn = document.getElementById('cancelRenameModalBtn');
  const saveRenameBtn = document.getElementById('saveRenameBtn');
  const deviceAliasInput = document.getElementById('deviceAliasInput');

  // Auth Actions
  if (loginForm) loginForm.addEventListener('submit', (e) => handleLogin(e, async () => {
    refreshSettingsData();
    await polling.refresh({ force: true });
    await fetchFiles();
    await loadFileSettings().catch(() => {});
    if (state.currentPage === 'settings') {
      switchSettingsSection(state.currentSettingsSection || 'general');
    }
    if (state.currentPage === 'onboarding') {
      void ensureInstallCommandReady();
    }
  }));
  if (btnLogout) btnLogout.addEventListener('click', handleLogout);

  // Header & Batch Dropdown Toggles
  const bindHeaderDropdown = (toggleId, menuId) => {
    const toggleBtn = document.getElementById(toggleId);
    const menu = document.getElementById(menuId);
    if (!toggleBtn || !menu) return;
    toggleBtn.addEventListener('click', (e) => {
      e.stopPropagation();
      const willOpen = !menu.classList.contains('is-open');
      closeAllDropdowns();
      if (willOpen) {
        menu.classList.add('is-open');
        toggleBtn.setAttribute('aria-expanded', 'true');
        if (menu.style && typeof menu.getBoundingClientRect === 'function' && typeof window !== 'undefined' && typeof window.innerWidth === 'number') {
          menu.style.left = '';
          menu.style.right = '';
          const rect = menu.getBoundingClientRect();
          if (rect.right > window.innerWidth - 8) {
            menu.style.left = 'auto';
            menu.style.right = '0';
          } else if (rect.left < 8) {
            menu.style.left = '0';
            menu.style.right = 'auto';
          }
        }
      }
    });
  };
  bindHeaderDropdown('userMenuToggleBtn', 'userProfileMenu');
  bindHeaderDropdown('batchActionsToggleBtn', 'batchActionsMenu');

  // Global Actions
  if (btnExportSSHConfig) btnExportSSHConfig.addEventListener('click', () => {
    closeAllDropdowns();
  });
  if (btnSyncAll) btnSyncAll.addEventListener('click', () => {
    closeAllDropdowns();
    void handleSyncAll();
  });
  if (btnUpgradeAll) btnUpgradeAll.addEventListener('click', () => {
    closeAllDropdowns();
    void handleUpgradeAll();
  });
  if (refreshBtn) {
    refreshBtn.addEventListener('click', () => {
      spinRefresh();
      void polling.refresh({ force: true });
    });
  }

  // Search & Filter & Sort & View Mode
  if (searchInput) {
    searchInput.addEventListener('input', () => {
      renderDevices();
    });
  }

  if (deviceSortSelect) {
    deviceSortSelect.value = state.deviceSortBy || 'default';
    deviceSortSelect.addEventListener('change', () => {
      state.deviceSortBy = deviceSortSelect.value || 'default';
      if (typeof localStorage !== 'undefined' && typeof localStorage.setItem === 'function') {
        localStorage.setItem('homeagent_device_sort', state.deviceSortBy);
      }
      renderDevices();
    });
  }

  if (viewToggleBtns && viewToggleBtns.length > 0) {
    const syncViewButtons = (mode) => {
      viewToggleBtns.forEach(btn => {
        const active = btn.dataset?.view === mode;
        if (btn.classList) {
          if (active) btn.classList.add('active');
          else btn.classList.remove('active');
        }
        btn.setAttribute?.('aria-pressed', active ? 'true' : 'false');
      });
    };
    syncViewButtons(state.deviceViewMode === 'cards' ? 'cards' : 'table');
    viewToggleBtns.forEach(btn => {
      btn.addEventListener('click', () => {
        const nextView = btn.dataset?.view === 'cards' ? 'cards' : 'table';
        state.deviceViewMode = nextView;
        if (typeof localStorage !== 'undefined' && typeof localStorage.setItem === 'function') {
          localStorage.setItem('homeagent_device_view', nextView);
        }
        syncViewButtons(nextView);
        renderDevices();
      });
    });
  }

  if (typeof window !== 'undefined' && typeof window.matchMedia === 'function') {
    const compactMedia = window.matchMedia('(max-width: 640px)');
    let wasCompact = Boolean(compactMedia.matches);
    const handleViewportBreak = () => {
      const nextCompact = Boolean(compactMedia.matches);
      if (nextCompact === wasCompact) return;
      wasCompact = nextCompact;
      if (state.currentPage === 'devices') renderDevices();
    };
    if (typeof compactMedia.addEventListener === 'function') {
      compactMedia.addEventListener('change', handleViewportBreak);
    }
    if (typeof window.addEventListener === 'function') {
      window.addEventListener('resize', handleViewportBreak);
    }
  }

  filterPills.forEach(pill => {
    pill.addEventListener('click', () => {
      filterPills.forEach(p => p.classList.remove('active'));
      pill.classList.add('active');
      state.currentFilter = pill.dataset.filter || 'all';
      renderDevices();
    });
  });

  // OS Tabs in Onboarding
  tabBtns.forEach(btn => {
    btn.addEventListener('click', () => {
      syncTablistSelection(tabBtns, b => b === btn);
      state.activeOSTab = btn.dataset.os;
      updateInstallCommand();
    });
  });
  bindTablistKeyboardNav(document);

  // Claim Token refresh button
  if (btnRefreshClaimToken) {
    btnRefreshClaimToken.addEventListener('click', async () => {
      const ok = await fetchOrRefreshClaimToken();
      if (ok) {
        showToast('已重新生成 Claim Token', 'success');
      } else {
        showToast('生成 Claim Token 失败，请检查权限或重试', 'error');
      }
    });
  }

  // Copy command button
  if (copyCommandBtn) {
    copyCommandBtn.addEventListener('click', () => {
      if (state.claimTokenConsumed) {
        showToast('当前单次凭据已被使用，请先点击「刷新凭据」生成新命令', 'warn');
        return;
      }
      const text = installCode ? installCode.innerText.trim() : '';
      if (!state.currentClaimToken || !text || text.includes('正在生成') || text.includes('只读访客') || text.includes('无法生成')) {
        showToast('安装命令尚未就绪，请先生成接入凭据', 'warn');
        return;
      }
      copyToClipboard(text, '安装命令已复制');
    });
  }

  // Settings Page Actions
  if (settingsSaveBtn) settingsSaveBtn.addEventListener('click', () => saveSettingsForm(() => {
    fetchDevices();
    fetchGitHubStatus();
    fetchCommands();
  }));
  if (settingsClearBtn) settingsClearBtn.addEventListener('click', () => clearSettingsToken(() => {
    fetchDevices();
  }));
  if (changePasswordForm) changePasswordForm.addEventListener('submit', handleChangePassword);

  // Modal backdrop click-to-close & dropdown close on outside click or ESC key
  bindModalBackdropClose();
  document.addEventListener('click', (e) => {
    if (!e.target.closest('.dropdown-wrapper')) {
      closeAllDropdowns();
    }
  });

  document.addEventListener('keydown', (e) => {
    if (e.key === 'Escape') {
      if (isAnyModalOpen()) {
        closeActiveModal();
        return;
      }
      closeAllDropdowns({ restoreFocus: true });
    }
  });

  // GitHub DOM Actions
  if (btnGithubLogin) btnGithubLogin.addEventListener('click', () => startGitHubDeviceFlow(async () => {
    await fetchGitHubStatus();
    await fetchDevices();
  }));
  if (btnGithubDisconnect) btnGithubDisconnect.addEventListener('click', () => handleDisconnectGitHub(async () => {
    await fetchGitHubStatus();
    await fetchDevices();
  }));
  if (copyGithubUserCodeBtn) {
    copyGithubUserCodeBtn.addEventListener('click', () => {
      const code = githubUserCodeDisplay ? githubUserCodeDisplay.innerText : '';
      copyToClipboard(code, '验证码已复制');
    });
  }
  if (closeGithubDeviceModalBtn) closeGithubDeviceModalBtn.addEventListener('click', closeGithubDeviceModal);
  if (cancelGithubDeviceModalBtn) cancelGithubDeviceModalBtn.addEventListener('click', closeGithubDeviceModal);

  // IP Modal
  if (closeIpModalBtn) closeIpModalBtn.addEventListener('click', closeIpModal);
  if (doneIpModalBtn) doneIpModalBtn.addEventListener('click', closeIpModal);

  // Rename Modal
  if (closeRenameModalBtn) closeRenameModalBtn.addEventListener('click', closeRenameModal);
  if (cancelRenameModalBtn) cancelRenameModalBtn.addEventListener('click', closeRenameModal);
  if (saveRenameBtn) saveRenameBtn.addEventListener('click', () => saveRenameDevice(fetchDevices));
  if (deviceAliasInput) {
    deviceAliasInput.addEventListener('keydown', (e) => {
      if (e.key === 'Enter') {
        e.preventDefault();
        saveRenameDevice(fetchDevices);
      }
    });
  }
}

export async function init() {
  initTheme();
  setCommandsUpdatedListener(() => {
    if (state.currentPage === 'deviceDetail' && state.currentDetailDeviceId && state.currentDetailSection === 'commands') {
      renderDeviceDetailView(state.currentDetailDeviceId, 'commands', { isPolling: true });
    }
  });
  polling ||= startPolling({ state, fetchDevices, fetchGitHubStatus, fetchCommands, fetchUsersList });
  if (!relativeTimeTimer && typeof setInterval === 'function') {
    relativeTimeTimer = setInterval(() => {
      if (document.visibilityState !== 'hidden') {
        refreshRelativeTimeElements(document);
      }
    }, 10000);
  }
  setupRouter((page, route) => {
    void polling.refresh();
    if (page === 'deviceDetail' && route) {
      renderDeviceDetailView(route.deviceId, route.section);
    } else if (page === 'onboarding') {
      if (state.isAuthenticated) {
        void ensureInstallCommandReady();
      }
    } else if (page === 'files') {
      fetchFiles();
    } else if (page === 'settings' && route) {
      switchSettingsSection(route.section || 'general');
    }
  });
  bindEventListeners();
  initSettingsForm();

  const ok = await checkAuthStatus();
  if (ok) {
    refreshSettingsData();
    void polling.refresh({ force: true });
    fetchFiles();
    loadFileSettings().catch(() => {});
    if (state.currentPage === 'settings') {
      switchSettingsSection(state.currentSettingsSection || 'general');
    }
    if (state.currentPage === 'onboarding') {
      void ensureInstallCommandReady();
    }
  }
}

if (document.readyState === 'loading') {
  document.addEventListener('DOMContentLoaded', init);
} else {
  init();
}
