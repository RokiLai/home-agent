import { startPolling } from './polling.js';
import { initFileAccessTokens } from './file-access-tokens.js';
import { state } from './state.js';
import { showToast, spinRefresh, copyToClipboard, addLog } from './utils.js';
import { setupRouter, openMobileSidebar, closeMobileSidebar } from './router.js';
import { checkAuthStatus, handleLogin, handleLogout, handleChangePassword } from './auth.js';
import { fetchOrRefreshClaimToken, updateInstallCommand, ensureInstallCommandReady } from './onboarding.js';
import { initSettingsForm, refreshSettingsData, saveSettingsForm, clearSettingsToken, switchSettingsSection } from './settings.js';
import { closeRenameModal, saveRenameDevice, closeIpModal, closeAllDropdowns, closeActiveModal, bindModalBackdropClose, isAnyModalOpen } from './modals.js';
import { fetchGitHubStatus, startGitHubDeviceFlow, closeGithubDeviceModal, handleDisconnectGitHub } from './github.js';
import { fetchDevices, handleSyncAll, handleUpgradeAll } from './devices/actions.js';
import { renderDevices, renderDeviceDetailView, renderDashboardFocus, refreshRelativeTimeElements, syncDashboardOnboardingVisibility } from './devices/render.js';
import { fetchCommands, setCommandsUpdatedListener } from './commands.js';
import { fetchUsersList } from './users.js';
import { fetchFiles, initFileShare, loadFileSettings } from './files.js';
import { syncTablistSelection, bindTablistKeyboardNav } from './a11y.js';

let polling;
let relativeTimeTimer = null;

export function bindEventListeners() {
  initFileAccessTokens();
	initFileShare();
  const sidebarToggleBtn = document.getElementById('sidebarToggleBtn');
  const sidebarCloseBtn = document.getElementById('sidebarCloseBtn');
  const sidebarBackdrop = document.getElementById('sidebarBackdrop');

  const loginForm = document.getElementById('loginForm');
  const btnLogout = document.getElementById('btnLogout');

  const btnSyncAll = document.getElementById('btnSyncAll');
  const btnUpgradeAll = document.getElementById('btnUpgradeAll');
  const refreshBtn = document.getElementById('refreshBtn');

  const searchInput = document.getElementById('deviceSearchInput');
  const deviceSortSelect = document.getElementById('deviceSortSelect');
  const viewToggleBtns = document.querySelectorAll('#deviceViewToggle .view-toggle-btn');
  const filterPills = document.querySelectorAll('#deviceFilterPills .filter-pill');
  const tabBtns = document.querySelectorAll('.tab-btn');
  const btnRefreshClaimToken = document.getElementById('btnRefreshClaimToken');

  const copyCommandBtn = document.getElementById('copyCommandBtn');
  const dashboardCopyBtn = document.getElementById('dashboardCopyBtn');
  const installCode = document.getElementById('installCommandCode');
  const dashboardInstallPreviewCode = document.getElementById('dashboardInstallPreviewCode');

  const settingsSaveBtn = document.getElementById('settingsSaveBtn');
  const settingsClearBtn = document.getElementById('settingsClearBtn');
  const changePasswordForm = document.getElementById('changePasswordForm');

  const clearLogsBtn = document.getElementById('clearLogsBtn');
  const eventLogContainer = document.getElementById('eventLogContainer');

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

  // Mobile Sidebar
  if (sidebarToggleBtn) sidebarToggleBtn.addEventListener('click', openMobileSidebar);
  if (sidebarCloseBtn) sidebarCloseBtn.addEventListener('click', closeMobileSidebar);
  if (sidebarBackdrop) sidebarBackdrop.addEventListener('click', closeMobileSidebar);

  // Auth Actions
  if (loginForm) loginForm.addEventListener('submit', (e) => handleLogin(e, async () => {
    refreshSettingsData();
    await polling.refresh({ force: true });
    await fetchFiles();
    await loadFileSettings().catch(() => {});
    if (state.currentPage === 'settings') {
      switchSettingsSection(state.currentSettingsSection || 'general');
    }
    if (state.currentPage === 'onboarding' || (state.currentPage === 'dashboard' && ((state.devicesLoaded && state.devices.length === 0) || state.dashboardOnboardingExpanded))) {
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

  const btnToggleDashboardCommand = document.getElementById('btnToggleDashboardCommand');
  if (btnToggleDashboardCommand) {
    btnToggleDashboardCommand.addEventListener('click', () => {
      state.dashboardOnboardingExpanded = !state.dashboardOnboardingExpanded;
      syncDashboardOnboardingVisibility();
      if (state.dashboardOnboardingExpanded && state.isAuthenticated) {
        void ensureInstallCommandReady();
      }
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
    syncViewButtons(state.deviceViewMode === 'table' ? 'table' : 'cards');
    viewToggleBtns.forEach(btn => {
      btn.addEventListener('click', () => {
        const nextView = btn.dataset?.view === 'table' ? 'table' : 'cards';
        state.deviceViewMode = nextView;
        if (typeof localStorage !== 'undefined' && typeof localStorage.setItem === 'function') {
          localStorage.setItem('homeagent_device_view', nextView);
        }
        syncViewButtons(nextView);
        renderDevices();
      });
    });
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

  // Copy command buttons
  const copyCommandText = (el) => {
    if (state.claimTokenConsumed) {
      showToast('当前单次凭据已被使用，请先点击「刷新凭据」生成新命令', 'warn');
      return;
    }
    const text = el ? el.innerText.trim() : '';
    if (!state.currentClaimToken || !text || text.includes('正在生成') || text.includes('只读访客') || text.includes('无法生成')) {
      showToast('安装命令尚未就绪，请先生成接入凭据', 'warn');
      return;
    }
    copyToClipboard(text, '安装命令已复制');
  };
  if (copyCommandBtn) {
    copyCommandBtn.addEventListener('click', () => copyCommandText(installCode));
  }
  if (dashboardCopyBtn) {
    dashboardCopyBtn.addEventListener('click', () => copyCommandText(dashboardInstallPreviewCode));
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

  // Logs
  if (clearLogsBtn) {
    clearLogsBtn.addEventListener('click', () => {
      if (eventLogContainer) {
        eventLogContainer.innerHTML = '';
        addLog('info', '日志已清空');
      }
    });
  }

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
      closeMobileSidebar();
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
  setCommandsUpdatedListener(() => {
    if (state.currentPage === 'dashboard') {
      renderDashboardFocus();
    } else if (state.currentPage === 'deviceDetail' && state.currentDetailDeviceId && state.currentDetailSection === 'commands') {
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
    } else if (page === 'dashboard') {
      renderDashboardFocus();
      syncDashboardOnboardingVisibility();
      if (state.isAuthenticated && ((state.devicesLoaded && state.devices.length === 0) || state.dashboardOnboardingExpanded)) {
        void ensureInstallCommandReady();
      }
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
