import { state } from '../state.js';
import { formatRelativeTime } from '../utils.js';
import { attachDeviceCardEvents } from './actions.js';
import { createDeviceCardHTML } from './render-card.js';
import { createDeviceTableHTML, sortDevicesList } from './render-table.js';

export function getDeviceSyncStatus(d) {
  if (!d) return 'pending';
  const status = d.sync_status || d.status || 'pending';
  if (status === 'succeeded') return 'synced';
  return status;
}

export function isDeviceSynced(d) {
  const status = getDeviceSyncStatus(d);
  return status === 'synced';
}

export function updateStats() {
  const statVersion = document.getElementById('statLatestVersion');
  const deviceListCount = document.getElementById('deviceListCount');
  const navDeviceBadge = document.getElementById('navDeviceBadge');

  const total = state.devices.length;
  let healthy = 0;
  let degraded = 0;
  let offline = 0;
  state.devices.forEach(dev => {
    const status = (dev.health && dev.health.status) || 'unknown';
    if (status === 'healthy') healthy++;
    else if (status === 'degraded') degraded++;
    else if (status === 'offline') offline++;
  });

  if (statVersion) {
    statVersion.innerText = state.serverHash ? state.serverHash.slice(0, 8) : '-';
    statVersion.title = state.serverHash || '暂无服务端配置 Hash';
  }

  if (deviceListCount) deviceListCount.innerText = `${total} 台设备`;
  if (navDeviceBadge) navDeviceBadge.innerText = total;

  const filterCounts = [
    ['filterCountAll', String(total)],
    ['filterCountHealthy', String(healthy)],
    ['filterCountDegraded', String(degraded)],
    ['filterCountOffline', String(offline)]
  ];
  for (const [id, text] of filterCounts) {
    const el = document.getElementById(id);
    if (el && el.textContent !== text) el.textContent = text;
  }
}

export function isDeviceOnline(d) {
  if (d.connected !== undefined) return Boolean(d.connected);
  if (!d.updated_at) return false;
  const diff = (Date.now() - new Date(d.updated_at).getTime()) / 1000;
  return diff < 45;
}

export function refreshRelativeTimeElements(root = document) {
  if (!root || typeof root.querySelectorAll !== 'function') return 0;
  let updated = 0;
  root.querySelectorAll('.device-last-sync[data-sync-updated-at]').forEach(el => {
    const raw = el.dataset?.syncUpdatedAt ?? el.getAttribute?.('data-sync-updated-at') ?? '';
    const nextText = formatRelativeTime(raw);
    if (el.textContent !== nextText) {
      el.textContent = nextText;
      updated++;
    }
  });
  return updated;
}

// Keep DOM-managed dropdown state and relative time text out of the display fingerprint.
// Event handlers update dropdown state directly, and relative time ticks update in place.
const renderedDeviceLists = new WeakMap();
function updateDeviceList(container, html) {
  const fingerprint = html
    .replace(/aria-expanded="(?:true|false)"/g, 'aria-expanded=""')
    .replace(/class="device-dropdown-menu(?: is-open)?\s*"/g, 'class="device-dropdown-menu"')
    .replace(/(<span class="detail-value device-last-sync" data-sync-updated-at="[^"]*">)[^<]*(<\/span>)/g, '$1$2');
  const previous = renderedDeviceLists.get(container);
  if (previous?.fingerprint === fingerprint && previous.firstChild === container.firstChild) {
    refreshRelativeTimeElements(container);
    return;
  }
  container.innerHTML = html;
  renderedDeviceLists.set(container, { fingerprint, firstChild: container.firstChild });
  attachDeviceCardEvents();
}

export function renderDevices() {
  const deviceContainer = document.getElementById('deviceContainer');
  const searchInput = document.getElementById('deviceSearchInput');
  if (!deviceContainer) return;

  const validFilters = ['all', 'healthy', 'degraded', 'offline'];
  if (!validFilters.includes(state.currentFilter)) {
    state.currentFilter = 'all';
    const filterPills = document.querySelectorAll('#deviceFilterPills .filter-pill, .filter-pill');
    filterPills.forEach(pill => {
      if (pill.dataset && pill.dataset.filter === 'all') {
        pill.classList.add('active');
      } else {
        pill.classList.remove('active');
      }
    });
  }

  const query = searchInput ? searchInput.value.trim().toLowerCase() : '';
  let filtered = state.devices;

  if (state.currentFilter === 'healthy') {
    filtered = filtered.filter(dev => dev.health && dev.health.status === 'healthy');
  } else if (state.currentFilter === 'degraded') {
    filtered = filtered.filter(dev => dev.health && dev.health.status === 'degraded');
  } else if (state.currentFilter === 'offline') {
    filtered = filtered.filter(dev => dev.health && dev.health.status === 'offline');
  }

  if (query) {
    filtered = filtered.filter(dev => {
      const hostname = (dev.hostname || '').toLowerCase();
      const alias = (dev.alias || '').toLowerCase();
      const id = (dev.id || '').toLowerCase();
      const rawIps = (dev.addresses || []).map(a => typeof a === 'string' ? a : (a.ip || '')).join(' ');
      const ddnsDomain = (dev.ddns_domain || '').toLowerCase();
      return hostname.includes(query) || alias.includes(query) || id.includes(query) || rawIps.includes(query) || ddnsDomain.includes(query);
    });
  }

  filtered = sortDevicesList(filtered, state.deviceSortBy);

  if (state.devices.length === 0 && !query && state.currentFilter === 'all') {
    deviceContainer.classList?.remove('device-grid-table');
    const ctaHTML = state.currentUser?.role !== 'viewer'
      ? '<a href="#/onboarding" class="btn btn-primary">接入第一台设备</a>'
      : '';
    updateDeviceList(deviceContainer, `
      <div class="empty-state empty-state-block">
        <svg width="40" height="40" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" class="empty-state-icon" aria-hidden="true">
          <rect x="2" y="2" width="20" height="8" rx="2" ry="2"/>
          <rect x="2" y="14" width="20" height="8" rx="2" ry="2"/>
          <line x1="6" y1="6" x2="6.01" y2="6"/>
          <line x1="6" y1="18" x2="6.01" y2="18"/>
        </svg>
        <p class="empty-state-text">还没有接入任何设备</p>
        ${ctaHTML}
      </div>
    `);
    return;
  }

  if (filtered.length === 0) {
    deviceContainer.classList?.remove('device-grid-table');
    updateDeviceList(deviceContainer, `
      <div class="empty-state empty-state-block">
        <svg width="40" height="40" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" class="empty-state-icon" aria-hidden="true">
          <circle cx="12" cy="12" r="10"/>
          <line x1="8" y1="12" x2="16" y2="12"/>
        </svg>
        <p class="empty-state-text">没有找到匹配的设备</p>
      </div>
    `);
    return;
  }

  const isCompactViewport = typeof window !== 'undefined' && typeof window.matchMedia === 'function' && window.matchMedia('(max-width: 640px)').matches;
  const effectiveView = (state.deviceViewMode !== 'cards' && !isCompactViewport) ? 'table' : 'cards';
  if (deviceContainer.classList) {
    if (effectiveView === 'table') deviceContainer.classList.add('device-grid-table');
    else deviceContainer.classList.remove('device-grid-table');
  }

  const listHTML = effectiveView === 'table'
    ? createDeviceTableHTML(filtered)
    : filtered.map(dev => createDeviceCardHTML(dev)).join('');
  updateDeviceList(deviceContainer, listHTML);
}

export { createDeviceCardHTML } from './render-card.js';
export { renderDeviceDetailView } from './render-detail.js';
export { createDeviceTableHTML, sortDevicesList } from './render-table.js';
