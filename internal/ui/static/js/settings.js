import { state, sanitizeHost } from './state.js';
import { showToast, addLog } from './utils.js';
import { updateInstallCommand } from './onboarding.js';
import { fetchUsersList } from './users.js';
import { fetchGitHubStatus } from './github.js';
import { loadFileSettings } from './files.js';
import { loadServerDomainBindings } from './settings-domain-bindings.js';
import { loadVersionStatus, initVersionStatusEvents } from './settings-version.js';
import { loadServerNetworkSettings, initServerNetworkEvents } from './settings-network.js';

export function switchSettingsSection(sectionName) {
  const validSections = ['general', 'version', 'network', 'files', 'users', 'github', 'about'];
  const isAll = !sectionName || sectionName === 'all';
  let section = isAll ? 'all' : (validSections.includes(sectionName) ? sectionName : 'general');

  // RBAC fallback protection: non-owner cannot switch to users section
  if (section === 'users' && state.currentUser && state.currentUser.role !== 'owner') {
    section = 'general';
  }
  state.currentSettingsSection = section;

  // Toggle section visibility
  const sections = document.querySelectorAll('.settings-section');
  sections.forEach(sec => {
    const secSection = (sec.dataset && sec.dataset.section) || (sec.id ? sec.id.replace('settingsSec', '').toLowerCase() : '');
    if (section === 'all') {
      if (secSection === 'users' && state.currentUser && state.currentUser.role !== 'owner') {
        sec.classList.remove('active');
      } else {
        sec.classList.add('active');
      }
    } else {
      if (secSection === section) {
        sec.classList.add('active');
      } else {
        sec.classList.remove('active');
      }
    }
  });

  // Toggle tabs
  const tabs = document.querySelectorAll('.settings-tab');
  tabs.forEach(tab => {
    const tabSection = (tab.dataset && tab.dataset.section) || '';
    if (section === 'all') {
      if (tabSection === 'all') {
        tab.classList.add('active');
      } else {
        tab.classList.remove('active');
      }
    } else {
      if (tabSection === section) {
        tab.classList.add('active');
      } else {
        tab.classList.remove('active');
      }
    }
  });

  // On demand data loading
  if (section === 'version' || section === 'about' || section === 'all') {
    loadVersionStatus();
  }
  if (section === 'general' || section === 'network' || section === 'all') {
    loadServerDomainBindings();
  }
  if (section === 'network' || section === 'all') {
    loadServerNetworkSettings();
  }
  if (section === 'files' || section === 'all') {
    loadFileSettings().catch(() => {});
  }
  if ((section === 'users' || section === 'all') && state.currentUser && state.currentUser.role === 'owner') {
    fetchUsersList();
  }
  if ((section === 'github' || section === 'all') && (!state.currentUser || !state.currentUser.role || state.currentUser.role === 'owner')) {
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
