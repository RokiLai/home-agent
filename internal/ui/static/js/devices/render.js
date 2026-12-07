import { state } from '../state.js';
import { escapeHTML, formatRelativeTime, getOSInfo } from '../utils.js';
import { attachDeviceCardEvents } from './actions.js';
import { createDeviceCardHTML } from './render-card.js';
import { mapCommandStatus } from '../commands.js';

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
  const statTotal = document.getElementById('statTotalDevices');
  const statSynced = document.getElementById('statSyncedDevices');
  const statPending = document.getElementById('statPendingDevices');
  const statVersion = document.getElementById('statLatestVersion');
  const deviceListCount = document.getElementById('deviceListCount');
  const dashboardDeviceCount = document.getElementById('dashboardDeviceCount');
  const navDeviceBadge = document.getElementById('navDeviceBadge');

  const total = state.devices.length;
  const synced = state.devices.filter(d => isDeviceSynced(d)).length;
  const pending = total - synced;

  if (statTotal) statTotal.innerText = total;
  if (statSynced) statSynced.innerText = synced;
  if (statPending) statPending.innerText = pending;
  if (statVersion) {
    statVersion.innerText = state.serverHash ? state.serverHash.slice(0, 8) : '-';
    statVersion.title = state.serverHash || '暂无服务端配置 Hash';
  }

  if (deviceListCount) deviceListCount.innerText = `${total} 台设备`;
  if (dashboardDeviceCount) dashboardDeviceCount.innerText = `${total} 台设备`;
  if (navDeviceBadge) navDeviceBadge.innerText = total;
}

export function isDeviceOnline(d) {
  if (d.connected !== undefined) return Boolean(d.connected);
  if (!d.updated_at) return false;
  const diff = (Date.now() - new Date(d.updated_at).getTime()) / 1000;
  return diff < 45;
}

export function renderDashboardSummary() {
  const dashboardDeviceSummary = document.getElementById('dashboardDeviceSummary');
  if (dashboardDeviceSummary) {
    if (state.devices.length === 0) {
      dashboardDeviceSummary.innerHTML = `
        <div class="text-muted" style="font-size:0.85rem; padding: 10px 0;">暂无接入设备，请通过快速接入向导添加新主机。</div>
      `;
    } else {
      const previewDevices = state.devices.slice(0, 6);
      dashboardDeviceSummary.innerHTML = previewDevices.map(d => {
        const online = isDeviceOnline(d);
        const displayName = d.alias ? `${escapeHTML(d.alias)} (${escapeHTML(d.hostname)})` : escapeHTML(d.hostname);
        const isSynced = isDeviceSynced(d);

        return `
          <div class="summary-device-chip">
            <div class="summary-device-left">
              <span class="pulse-dot" style="background-color: ${online ? 'var(--emerald)' : 'var(--text-muted)'}; box-shadow: ${online ? '0 0 6px var(--emerald)' : 'none'};"></span>
              <div style="min-width: 0;">
                <div style="font-size: 0.86rem; font-weight: 600; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; max-width: 170px;">
                  ${displayName}
                </div>
                <div class="font-mono text-muted" style="font-size: 0.7rem;">${escapeHTML(d.os || 'Unknown')} • ${escapeHTML(d.arch || '')}</div>
              </div>
            </div>
            <span class="status-badge ${isSynced ? 'status-synced' : 'status-pending'}">
              ${isSynced ? 'SYNCED' : 'PENDING'}
            </span>
          </div>
        `;
      }).join('');
    }
  }
  renderDashboardFocus();
}

export function renderDashboardFocus() {
  const actionableList = document.getElementById('dashboardActionableList');
  const recentCommandsList = document.getElementById('dashboardRecentCommandsList');
  const healthStatsSummary = document.getElementById('dashboardHealthStatsSummary');

  const total = state.devices.length;
  let healthyCount = 0;
  let degradedCount = 0;
  let offlineCount = 0;
  let unknownCount = 0;

  state.devices.forEach(d => {
    const s = (d.health && d.health.status) || 'unknown';
    if (s === 'healthy') healthyCount++;
    else if (s === 'degraded') degradedCount++;
    else if (s === 'offline') offlineCount++;
    else unknownCount++;
  });

  if (healthStatsSummary) {
    healthStatsSummary.innerHTML = `
      <div class="health-stat-pill stat-healthy"><span class="pulse-dot" style="background-color: var(--emerald);"></span> 正常 ${healthyCount}</div>
      <div class="health-stat-pill stat-degraded"><span class="pulse-dot" style="background-color: var(--amber);"></span> 异常 ${degradedCount}</div>
      <div class="health-stat-pill stat-offline"><span class="pulse-dot" style="background-color: var(--rose);"></span> 离线 ${offlineCount}</div>
      ${unknownCount > 0 ? `<div class="health-stat-pill stat-unknown"><span class="pulse-dot" style="background-color: var(--text-muted);"></span> 未知 ${unknownCount}</div>` : ''}
    `;
  }

  if (actionableList) {
    if (total === 0) {
      actionableList.innerHTML = `<div class="text-muted" style="padding: 16px; text-align: center;">暂无接入设备，请通过添加设备接入新主机。</div>`;
    } else {
      // Actionable: offline first, then degraded, stable sort by id
      const actionable = state.devices
        .filter(d => d.health && (d.health.status === 'offline' || d.health.status === 'degraded'))
        .sort((a, b) => {
          const rank = s => s === 'offline' ? 0 : 1;
          const diff = rank(a.health.status) - rank(b.health.status);
          if (diff !== 0) return diff;
          return a.id.localeCompare(b.id);
        })
        .slice(0, 10);

      if (actionable.length === 0) {
        actionableList.innerHTML = `<div class="dashboard-empty-ok" style="padding: 16px; text-align: center; color: var(--emerald); font-weight: 500;">✓ 全网设备运行状态良好，暂无待处理异常。</div>`;
      } else {
        actionableList.innerHTML = actionable.map(d => {
          const isOffline = d.health.status === 'offline';
          const reasons = d.health.reasons || [];
          const mainReason = reasons.length > 0 ? reasons[0].summary : (isOffline ? '设备当前处于离线状态' : '存在异常状态');
          const remaining = reasons.length > 1 ? `（还有 ${reasons.length - 1} 项）` : '';
          const devName = d.alias || d.hostname || d.id;

          return `
            <div class="actionable-device-card ${isOffline ? 'border-offline' : 'border-degraded'}">
              <div class="actionable-header">
                <span class="actionable-name">${escapeHTML(devName)}</span>
                <span class="status-badge ${isOffline ? 'health-offline' : 'health-degraded'}">
                  ${isOffline ? 'OFFLINE' : 'DEGRADED'}
                </span>
              </div>
              <div class="actionable-reason text-muted" style="font-size: 0.82rem; margin: 4px 0;">
                ${escapeHTML(mainReason)} ${escapeHTML(remaining)}
              </div>
              <div class="actionable-footer">
                <a href="#/devices/${encodeURIComponent(d.id)}/health" class="btn btn-sm btn-outline-secondary">查看健康原因</a>
              </div>
            </div>
          `;
        }).join('');
      }
    }
  }

  if (recentCommandsList) {
    const recents = (state.recentCommands || []).slice(0, 5);
    if (recents.length === 0) {
      recentCommandsList.innerHTML = `<div class="text-muted" style="padding: 16px; text-align: center;">暂无最近操作记录</div>`;
    } else {
      recentCommandsList.innerHTML = recents.map(c => `
        <div class="recent-command-row" style="display: flex; justify-content: space-between; align-items: center; padding: 8px 0; border-bottom: 1px solid var(--border-color);">
          <div>
            <div style="font-weight: 600; font-size: 0.85rem;">${escapeHTML(c.kind)} · <span class="font-mono">${escapeHTML(c.device_id)}</span></div>
            <div class="text-muted" style="font-size: 0.75rem;">${escapeHTML(new Date(c.created_at).toLocaleTimeString())}</div>
          </div>
          <div>
            <span class="status-badge" title="${escapeHTML(c.status)}">${escapeHTML(mapCommandStatus(c.status))}</span>
          </div>
        </div>
      `).join('');
    }
  }
}

// Keep DOM-managed dropdown state out of the display fingerprint. Its event
// handlers already update the menu and aria-expanded without a list rebuild.
const renderedDeviceLists = new WeakMap();
function updateDeviceList(container, html) {
  const fingerprint = html
    .replace(/aria-expanded="(?:true|false)"/g, 'aria-expanded=""')
    .replace(/class="device-dropdown-menu(?: is-open)?\s*"/g, 'class="device-dropdown-menu"');
  const previous = renderedDeviceLists.get(container);
  if (previous?.fingerprint === fingerprint && previous.firstChild === container.firstChild) return;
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

  // Apply Filter Pills
  if (state.currentFilter === 'healthy') {
    filtered = filtered.filter(d => d.health && d.health.status === 'healthy');
  } else if (state.currentFilter === 'degraded') {
    filtered = filtered.filter(d => d.health && d.health.status === 'degraded');
  } else if (state.currentFilter === 'offline') {
    filtered = filtered.filter(d => d.health && d.health.status === 'offline');
  }

  // Apply Search
  if (query) {
    filtered = filtered.filter(d => {
      const hostname = (d.hostname || '').toLowerCase();
      const alias = (d.alias || '').toLowerCase();
      const id = (d.id || '').toLowerCase();
      const rawIps = (d.addresses || []).map(a => typeof a === 'string' ? a : (a.ip || '')).join(' ');
      const ddnsDomain = (d.ddns_domain || '').toLowerCase();
      return hostname.includes(query) || alias.includes(query) || id.includes(query) || rawIps.includes(query) || ddnsDomain.includes(query);
    });
  }

  if (filtered.length === 0) {
    updateDeviceList(deviceContainer, `
      <div class="empty-state" style="grid-column: 1 / -1; text-align: center; padding: 40px 20px; color: var(--text-muted);">
        <svg width="40" height="40" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" style="margin-bottom: 10px; opacity: 0.5;">
          <circle cx="12" cy="12" r="10"/>
          <line x1="8" y1="12" x2="16" y2="12"/>
        </svg>
        <p style="font-size: 0.9rem;">没有找到匹配的设备</p>
      </div>
    `);
    return;
  }

  updateDeviceList(deviceContainer, filtered.map(d => createDeviceCardHTML(d)).join(''));
}


export { createDeviceCardHTML } from './render-card.js';
export { renderDeviceDetailView } from './render-detail.js';
