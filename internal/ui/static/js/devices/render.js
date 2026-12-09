import { state } from '../state.js';
import { escapeHTML, formatRelativeTime, getOSInfo, setHTMLIfChanged } from '../utils.js';
import { attachDeviceCardEvents } from './actions.js';
import { createDeviceCardHTML } from './render-card.js';
import { createDeviceTableHTML, sortDevicesList } from './render-table.js';
import { getHealthStatusMeta, getSyncStatusMeta } from './status-labels.js';
import { formatCommandKind, mapCommandStatus } from '../commands.js';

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
  const statHealthy = document.getElementById('statHealthyDevices');
  const statSynced = document.getElementById('statSyncedDevices');
  const statPending = document.getElementById('statPendingDevices');
  const statVersion = document.getElementById('statLatestVersion');
  const deviceListCount = document.getElementById('deviceListCount');
  const dashboardDeviceCount = document.getElementById('dashboardDeviceCount');
  const navDeviceBadge = document.getElementById('navDeviceBadge');

  const total = state.devices.length;
  const synced = state.devices.filter(d => isDeviceSynced(d)).length;
  let healthy = 0;
  let degraded = 0;
  let offline = 0;
  state.devices.forEach(d => {
    const status = (d.health && d.health.status) || 'unknown';
    if (status === 'healthy') healthy++;
    else if (status === 'degraded') degraded++;
    else if (status === 'offline') offline++;
  });
  const attention = degraded + offline;

  if (statTotal) statTotal.innerText = total;
  if (statHealthy) statHealthy.innerText = healthy;
  if (statPending) {
    statPending.innerText = attention;
    statPending.title = `异常 ${degraded} 台 · 离线 ${offline} 台`;
  }
  if (statSynced) {
    statSynced.innerText = synced;
    statSynced.title = `已同步 ${synced} / ${total} 台`;
  }
  if (statVersion) {
    statVersion.innerText = state.serverHash ? state.serverHash.slice(0, 8) : '-';
    statVersion.title = state.serverHash || '暂无服务端配置 Hash';
  }

  if (deviceListCount) deviceListCount.innerText = `${total} 台设备`;
  if (dashboardDeviceCount) dashboardDeviceCount.innerText = `${total} 台设备`;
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

export function syncDashboardOnboardingVisibility() {
  const commandWrap = document.getElementById('dashboardOnboardingCommandWrap');
  const toggleBtn = document.getElementById('btnToggleDashboardCommand');
  const isEmptyFleet = Boolean(state.devicesLoaded && state.devices.length === 0);
  const shouldExpand = isEmptyFleet || Boolean(state.dashboardOnboardingExpanded);

  if (commandWrap?.classList) {
    if (shouldExpand) commandWrap.classList.remove('hidden');
    else commandWrap.classList.add('hidden');
  }
  if (toggleBtn) {
    if (toggleBtn.classList) {
      if (isEmptyFleet) toggleBtn.classList.add('hidden');
      else toggleBtn.classList.remove('hidden');
    }
    toggleBtn.textContent = shouldExpand ? '收起快捷命令' : '显示快捷命令';
    toggleBtn.setAttribute?.('aria-expanded', String(shouldExpand));
  }
  return isEmptyFleet;
}

export function renderDashboardSummary() {
  const dashboardDeviceSummary = document.getElementById('dashboardDeviceSummary');
  if (dashboardDeviceSummary && dashboardDeviceSummary.style?.display !== 'none') {
    if (state.devices.length === 0) {
      setHTMLIfChanged(dashboardDeviceSummary, `
        <div class="text-muted dashboard-empty-note">暂无接入设备，请通过快速接入向导添加新主机。</div>
      `);
    } else {
      const previewDevices = state.devices.slice(0, 6);
      setHTMLIfChanged(dashboardDeviceSummary, previewDevices.map(d => {
        const online = isDeviceOnline(d);
        const displayName = d.alias ? `${escapeHTML(d.alias)} (${escapeHTML(d.hostname)})` : escapeHTML(d.hostname);
        const syncMeta = getSyncStatusMeta(isDeviceSynced(d) ? 'synced' : (d.sync_status || 'pending'));

        return `
          <div class="summary-device-chip">
            <div class="summary-device-left">
              <span class="pulse-dot ${online ? 'pulse-dot-online' : 'pulse-dot-offline'}"></span>
              <div class="summary-device-info">
                <div class="summary-device-name">
                  ${displayName}
                </div>
                <div class="font-mono text-muted summary-device-meta">${escapeHTML(d.os || 'Unknown')} • ${escapeHTML(d.arch || '')}</div>
              </div>
            </div>
            <span class="status-badge ${syncMeta.className}" title="${syncMeta.title}">
              ${syncMeta.label}
            </span>
          </div>
        `;
      }).join(''));
    }
  }
  syncDashboardOnboardingVisibility();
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
    setHTMLIfChanged(healthStatsSummary, `
      <div class="health-stat-pill stat-healthy"><span class="pulse-dot pulse-dot-emerald"></span> 正常 ${healthyCount}</div>
      <div class="health-stat-pill stat-degraded"><span class="pulse-dot pulse-dot-amber"></span> 异常 ${degradedCount}</div>
      <div class="health-stat-pill stat-offline"><span class="pulse-dot pulse-dot-rose"></span> 离线 ${offlineCount}</div>
      ${unknownCount > 0 ? `<div class="health-stat-pill stat-unknown"><span class="pulse-dot pulse-dot-muted"></span> 未知 ${unknownCount}</div>` : ''}
    `);
  }

  if (actionableList) {
    if (total === 0) {
      setHTMLIfChanged(actionableList, `<div class="text-muted dashboard-empty-center">暂无接入设备，请通过添加设备接入新主机。</div>`);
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
        setHTMLIfChanged(actionableList, `<div class="dashboard-empty-ok">✓ 全网设备运行状态良好，暂无待处理异常。</div>`);
      } else {
        setHTMLIfChanged(actionableList, actionable.map(d => {
          const isOffline = d.health.status === 'offline';
          const healthMeta = getHealthStatusMeta(d.health.status);
          const reasons = d.health.reasons || [];
          const mainReason = reasons.length > 0 ? reasons[0].summary : (isOffline ? '设备当前处于离线状态' : '存在异常状态');
          const remaining = reasons.length > 1 ? `（还有 ${reasons.length - 1} 项）` : '';
          const devName = d.alias || d.hostname || d.id;

          return `
            <div class="actionable-device-card ${isOffline ? 'border-offline' : 'border-degraded'}">
              <div class="actionable-header">
                <span class="actionable-name">${escapeHTML(devName)}</span>
                <span class="status-badge ${healthMeta.className}" title="${healthMeta.code}">
                  ${healthMeta.shortLabel}
                </span>
              </div>
              <div class="actionable-reason actionable-reason-line text-muted">
                ${escapeHTML(mainReason)} ${escapeHTML(remaining)}
              </div>
              <div class="actionable-footer">
                <a href="#/devices/${encodeURIComponent(d.id)}/health" class="btn btn-sm btn-secondary">查看健康原因</a>
              </div>
            </div>
          `;
        }).join(''));
      }
    }
  }

  if (recentCommandsList) {
    const recents = (state.recentCommands || []).slice(0, 5);
    if (recents.length === 0) {
      setHTMLIfChanged(recentCommandsList, `<div class="text-muted dashboard-empty-center">暂无最近操作记录</div>`);
    } else {
      const deviceNameById = new Map(
        (state.devices || []).map(d => [d.id, (d.alias && d.alias.trim()) || d.hostname || d.id])
      );
      setHTMLIfChanged(recentCommandsList, recents.map(c => {
        const deviceLabel = deviceNameById.get(c.device_id) || c.device_id;
        return `
        <div class="recent-command-row">
          <div>
            <div class="recent-command-title">${escapeHTML(formatCommandKind(c.kind))} · <span class="recent-command-device" title="${escapeHTML(c.device_id)}">${escapeHTML(deviceLabel)}</span></div>
            <div class="text-muted recent-command-time">${escapeHTML(new Date(c.created_at).toLocaleTimeString())}</div>
          </div>
          <div>
            <span class="status-badge" title="${escapeHTML(c.status)}">${escapeHTML(mapCommandStatus(c.status))}</span>
          </div>
        </div>
      `;
      }).join(''));
    }
  }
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

  filtered = sortDevicesList(filtered, state.deviceSortBy);

  if (filtered.length === 0) {
    deviceContainer.classList?.remove('device-grid-table');
    updateDeviceList(deviceContainer, `
      <div class="empty-state empty-state-block">
        <svg width="40" height="40" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" class="empty-state-icon">
          <circle cx="12" cy="12" r="10"/>
          <line x1="8" y1="12" x2="16" y2="12"/>
        </svg>
        <p class="empty-state-text">没有找到匹配的设备</p>
      </div>
    `);
    return;
  }

  const isCompactViewport = typeof window !== 'undefined' && typeof window.matchMedia === 'function' && window.matchMedia('(max-width: 640px)').matches;
  const effectiveView = (state.deviceViewMode === 'table' && !isCompactViewport) ? 'table' : 'cards';
  if (deviceContainer.classList) {
    if (effectiveView === 'table') deviceContainer.classList.add('device-grid-table');
    else deviceContainer.classList.remove('device-grid-table');
  }

  const listHTML = effectiveView === 'table'
    ? createDeviceTableHTML(filtered)
    : filtered.map(d => createDeviceCardHTML(d)).join('');
  updateDeviceList(deviceContainer, listHTML);
}


export { createDeviceCardHTML } from './render-card.js';
export { renderDeviceDetailView } from './render-detail.js';
export { createDeviceTableHTML, sortDevicesList } from './render-table.js';
