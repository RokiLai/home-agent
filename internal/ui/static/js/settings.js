import { state, sanitizeHost } from './state.js';
import { showToast, addLog } from './utils.js';
import { updateInstallCommand } from './onboarding.js';
import { fetchUsersList } from './users.js';
import { fetchGitHubStatus } from './github.js';
import { loadFileSettings } from './files.js';
import { loadServerDomainBindings } from './settings-domain-bindings.js';
import { loadVersionStatus, initVersionStatusEvents } from './settings-version.js';
import { loadServerNetworkSettings, initServerNetworkEvents } from './settings-network.js';
import { syncTablistSelection } from './a11y.js';
import { normalizeSettingsSection } from './router.js';

export function switchSettingsSection(sectionName) {
  const normalized = normalizeSettingsSection(sectionName);
  const isAll = normalized === 'all';
  let section = normalized;
  const isNonOwner = Boolean(state.currentUser && state.currentUser.role && state.currentUser.role !== 'owner');

  // RBAC fallback protection: non-owner cannot switch to access section
  if (section === 'access' && isNonOwner) {
    section = 'general';
  }
  state.currentSettingsSection = section;

  // Toggle section visibility
  const sections = document.querySelectorAll('.settings-section');
  sections.forEach(sec => {
    const secGroup = sec.dataset?.group || '';
    const secSection = (sec.dataset && sec.dataset.section) || (sec.id ? sec.id.replace('settingsSec', '').toLowerCase() : '');
    const isOwnerOnly = secGroup === 'access' || secSection === 'users' || secSection === 'github';
    if (isAll) {
      if (isOwnerOnly && isNonOwner) {
        sec.classList.remove('active');
      } else {
        sec.classList.add('active');
      }
    } else {
      const matches = secGroup ? (secGroup === section) : (secSection === section);
      if (matches && !(isOwnerOnly && isNonOwner)) {
        sec.classList.add('active');
      } else {
        sec.classList.remove('active');
      }
    }
  });

  // Toggle tabs
  const tabs = document.querySelectorAll('.settings-tab');
  syncTablistSelection(tabs, tab => {
    const tabSection = (tab.dataset && tab.dataset.section) || '';
    return section === 'all' ? tabSection === 'all' : tabSection === section;
  });

  // On demand data loading
  if (section === 'general' || section === 'all') {
    loadVersionStatus();
    loadFileSettings().catch(() => {});
  }
  if (section === 'network' || section === 'all') {
    loadServerDomainBindings();
    loadServerNetworkSettings();
  }
  if ((section === 'access' || section === 'all') && state.currentUser && state.currentUser.role === 'owner') {
    fetchUsersList();
  }
  if ((section === 'access' || section === 'all') && (!state.currentUser || !state.currentUser.role || state.currentUser.role === 'owner')) {
    fetchGitHubStatus();
  }
}

export function initSettingsForm() {
  const settingsServerUrlInput = document.getElementById('settingsServerUrlInput');
  if (settingsServerUrlInput) {
    settingsServerUrlInput.value = localStorage.getItem('homeagent_server_url') || '';
  }

  initServerNetworkEvents();
  initVersionStatusEvents();
}

export function refreshSettingsData() {
  loadServerNetworkSettings();
  loadServerDomainBindings();
  loadVersionStatus();
}

export function saveSettingsForm(onSettingsChanged) {
  const settingsServerUrlInput = document.getElementById('settingsServerUrlInput');
  const newServer = settingsServerUrlInput ? settingsServerUrlInput.value.trim() : '';

  if (newServer) {
    const cleanServer = sanitizeHost(newServer);
    if (cleanServer) {
      localStorage.setItem('homeagent_server_url', cleanServer);
    } else {
      localStorage.removeItem('homeagent_server_url');
    }
    state.serverHost = cleanServer;
  } else {
    localStorage.removeItem('homeagent_server_url');
    state.serverHost = '';
  }

  updateInstallCommand();
  showToast('服务端地址设置已保存');
  addLog('success', '已更新服务端通信参数配置');
  if (onSettingsChanged) {
    onSettingsChanged();
  }
}

export function clearSettingsToken(onSettingsChanged) {
  const settingsServerUrlInput = document.getElementById('settingsServerUrlInput');
  if (settingsServerUrlInput) settingsServerUrlInput.value = '';
  localStorage.removeItem('homeagent_server_url');
  state.serverHost = '';
  updateInstallCommand();
  showToast('已重置服务端地址设置');
  addLog('info', '已重置服务端通信参数');
  if (onSettingsChanged) {
    onSettingsChanged();
  }
}

export * from './settings-domain-bindings.js';
export * from './settings-version.js';
export * from './settings-network.js';
