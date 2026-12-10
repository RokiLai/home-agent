import { state } from './state.js';
import { fetchOrRefreshClaimToken, beginOnboardingWatch } from './onboarding.js';

export const pageMeta = {
  devices: {
    title: '设备',
    desc: '管理已接入主机、SSH 连接与运行状态'
  },
  files: {
    title: '文件中转',
    desc: '临时文件上传、下载与限时分享'
  },
  commands: {
    title: '操作记录',
    desc: '控制命令下发与执行状态'
  },
  settings: {
    title: '系统设置',
    desc: '版本更新、网络域名与权限配置'
  },
  deviceDetail: {
    title: '设备详情',
    desc: '运行状态、连接访问与设备配置'
  },
  onboarding: {
    title: '接入新设备',
    desc: '单行命令自动注册并启动守护进程'
  }
};

const knownDetailSections = new Set(['overview', 'health', 'ssh', 'network', 'commands', 'settings']);

export function normalizeDetailSection(raw) {
  if (raw === 'network' || raw === 'settings') return 'network';
  if (raw === 'commands') return 'commands';
  return 'overview';
}

export function normalizeSettingsSection(raw) {
  if (raw === 'network') return 'network';
  if (raw === 'access' || raw === 'users' || raw === 'github') return 'access';
  if (raw === 'all') return 'all';
  return 'general';
}

export function navigateDeviceDetailSection(section) {
  const deviceId = state.currentDetailDeviceId;
  if (!deviceId || !knownDetailSections.has(section)) return false;
  const normalized = normalizeDetailSection(section);
  window.location.hash = `#/devices/${encodeURIComponent(deviceId)}/${normalized}`;
  return true;
}

if (typeof window !== 'undefined') {
  window.navigateDeviceDetailSection = navigateDeviceDetailSection;
}

export function parseRoute(hashString) {
  const clean = (hashString || '').replace(/^#\/?/, '').trim();
  if (!clean) return { page: 'devices', deviceId: null, section: null };
  const parts = clean.split('/').filter(Boolean);
  const root = parts[0];

  if (root === 'devices') {
    if (parts.length >= 2) {
      const section = normalizeDetailSection(parts[2] || 'overview');
      let deviceId = parts[1];
      try {
        deviceId = decodeURIComponent(parts[1]);
      } catch (_) {}
      return {
        page: 'deviceDetail',
        deviceId,
        section
      };
    }
    return { page: 'devices', deviceId: null, section: null };
  }

  if (root === 'settings') {
    return {
      page: 'settings',
      deviceId: null,
      section: normalizeSettingsSection(parts[1] || 'general')
    };
  }

  if (root === 'users' || root === 'github') {
    return { page: 'settings', deviceId: null, section: 'access' };
  }

  if (root === 'dashboard') {
    return { page: 'devices', deviceId: null, section: null };
  }

  if (root === 'files' || root === 'commands' || root === 'onboarding') {
    return { page: root, deviceId: null, section: null };
  }

  return { page: 'devices', deviceId: null, section: null };
}

export function setupRouter(onRouteChanged) {
  function handleRoute() {
    const route = parseRoute(window.location.hash);
    switchPage(route.page, route);
    if (onRouteChanged) {
      onRouteChanged(route.page, route);
    }
  }

  window.addEventListener('hashchange', handleRoute);
  handleRoute();
}

export function switchPage(pageName, routeParams = {}) {
  if (pageName === 'dashboard') {
    pageName = 'devices';
  } else if (pageName === 'users' || pageName === 'github') {
    pageName = 'settings';
    routeParams = { ...routeParams, section: 'access' };
  }

  if (!pageMeta[pageName]) pageName = 'devices';
  const prevPage = state.currentPage;
  state.currentPage = pageName;
  if (routeParams.deviceId) {
    state.currentDetailDeviceId = routeParams.deviceId;
    state.currentDetailSection = normalizeDetailSection(routeParams.section || 'overview');
  }
  if (pageName === 'settings') {
    state.currentSettingsSection = normalizeSettingsSection(routeParams.section || 'general');
  }

  const navItems = document.querySelectorAll('.nav-item');
  const currentPageTitle = document.getElementById('currentPageTitle');
  const currentPageDesc = document.getElementById('currentPageDesc');

  const activeNavPage = (pageName === 'deviceDetail' || pageName === 'onboarding') ? 'devices' : pageName;

  navItems.forEach(item => {
    const isActive = item.dataset?.page === activeNavPage;
    if (item.classList) {
      if (isActive) item.classList.add('active');
      else item.classList.remove('active');
    }
    if (isActive) item.setAttribute?.('aria-current', 'page');
    else item.removeAttribute?.('aria-current');
  });

  document.querySelectorAll('.page-view').forEach(view => {
    view.classList.remove('active');
  });
  const activeView = document.getElementById('page' + pageName.charAt(0).toUpperCase() + pageName.slice(1));
  if (activeView) {
    activeView.classList.add('active');
  }

  if (prevPage && prevPage !== pageName && typeof window !== 'undefined' && typeof window.scrollTo === 'function') {
    window.scrollTo(0, 0);
  }

  const adminMain = (typeof document.getElementById === 'function' ? document.getElementById('adminMain') : null) ||
    (typeof document.querySelector === 'function' ? document.querySelector('.admin-main') : null);
  if (adminMain) {
    if (adminMain.dataset) {
      adminMain.dataset.page = pageName;
    } else if (typeof adminMain.setAttribute === 'function') {
      adminMain.setAttribute('data-page', pageName);
    }
  }

  if (currentPageTitle && pageMeta[pageName]) {
    currentPageTitle.innerText = pageMeta[pageName].title;
  }
  if (currentPageDesc && pageMeta[pageName]) {
    currentPageDesc.innerText = pageMeta[pageName].desc;
  }

  if (pageName === 'onboarding' && state.isAuthenticated && state.currentUser?.role !== 'viewer') {
    if (prevPage !== 'onboarding' || state.onboardingBaselineIds === null) {
      beginOnboardingWatch();
    }
    if (!state.currentClaimToken || state.claimTokenConsumed || (state.claimTokenExpiresAt && new Date() > state.claimTokenExpiresAt)) {
      fetchOrRefreshClaimToken();
    }
  }
}
