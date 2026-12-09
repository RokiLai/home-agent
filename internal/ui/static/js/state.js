export function sanitizeHost(url) {
  if (!url) return '';
  const clean = url.trim().replace(/\/+$/, '');
  return clean === window.location.origin ? '' : clean;
}

export const state = {
  devices: [],
  devicesLoaded: false,
  serverHash: '',
  serverHost: sanitizeHost(typeof localStorage !== 'undefined' && typeof localStorage.getItem === 'function' ? localStorage.getItem('homeagent_server_url') : ''),
  publicUrl: '',
  activeOSTab: 'darwin',
  isFetching: false,
  currentFilter: 'all', // all, healthy, degraded, offline
  deviceSortBy: (typeof localStorage !== 'undefined' && typeof localStorage.getItem === 'function' && localStorage.getItem('homeagent_device_sort')) || 'default',
  deviceViewMode: (typeof localStorage !== 'undefined' && typeof localStorage.getItem === 'function' && localStorage.getItem('homeagent_device_view')) || 'cards',
  currentPage: 'dashboard',
  currentClaimToken: '',
  claimTokenExpiresAt: null,
  claimTokenConsumed: false,
  claimCountdownTimer: null,
  onboardingBaselineIds: null,
  onboardingDetectedDevices: [],
  dashboardOnboardingExpanded: false,
  isAuthenticated: false,
  authEpoch: 0,
  claimTokenRequestSeq: 0,
  currentUser: { id: '', username: '', role: 'owner', permissions: [] },
  usersList: [],
  wakingDevices: new Set(),
  upgradingDevices: new Set(),
  shuttingDownDevices: new Set(),
  openDropdownDevID: null,
  latestGitHubData: null,
  currentRenameDeviceId: '',
  currentShareDeviceId: '',
  currentTransferDeviceId: '',
  recentCommands: [],
  currentDetailDeviceId: '',
  currentDetailSection: 'overview',
  currentSettingsSection: 'general'
};
