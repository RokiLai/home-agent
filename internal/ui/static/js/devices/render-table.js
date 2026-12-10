import { state } from '../state.js';
import { escapeHTML, getOSInfo } from '../utils.js';
import { getDeviceSyncStatus, isDeviceOnline } from './render.js';
import { getHealthStatusMeta, getSyncStatusMeta } from './status-labels.js';
import { buildDeviceAddressChipsHTML, createDeviceActionsMenuHTML, resolveDeviceSSHCommand } from './render-card.js';

function getDisplayName(dev) {
  return (dev?.alias && dev.alias.trim()) || dev?.hostname || dev?.id || '';
}

function getHealthRank(dev) {
  const status = dev?.health?.status || 'unknown';
  if (status === 'offline') return 0;
  if (status === 'degraded') return 1;
  if (status === 'unknown') return 2;
  return 3;
}

export function sortDevicesList(devices, sortBy = 'default') {
  const list = Array.isArray(devices) ? [...devices] : [];
  if (sortBy === 'name') {
    list.sort((a, b) => getDisplayName(a).localeCompare(getDisplayName(b), 'zh-CN'));
  } else if (sortBy === 'status') {
    list.sort((a, b) => getHealthRank(a) - getHealthRank(b) || getDisplayName(a).localeCompare(getDisplayName(b), 'zh-CN'));
  } else if (sortBy === 'last_sync') {
    list.sort((a, b) => {
      const aTime = a?.sync_updated_at ? (Date.parse(a.sync_updated_at) || 0) : 0;
      const bTime = b?.sync_updated_at ? (Date.parse(b.sync_updated_at) || 0) : 0;
      return (bTime - aTime) || getDisplayName(a).localeCompare(getDisplayName(b), 'zh-CN');
    });
  }
  return list;
}

function renderTableRowHTML(dev) {
  const online = isDeviceOnline(dev);
  const hasAlias = Boolean(dev.alias && dev.alias.trim());
  const displayName = getDisplayName(dev);
  const osInfo = getOSInfo(dev.os);
  const isWaking = state.wakingDevices.has(dev.id);
  const isUpgrading = state.upgradingDevices.has(dev.id);
  const isShuttingDown = state.shuttingDownDevices.has(dev.id);
  const syncMeta = getSyncStatusMeta(getDeviceSyncStatus(dev));

  let healthBadge = '';
  if (dev.health) {
    const hStatus = dev.health.status || 'unknown';
    const reasonsCount = dev.health.reasons ? dev.health.reasons.length : 0;
    const healthMeta = getHealthStatusMeta(hStatus, reasonsCount);
    const reasonTitles = reasonsCount > 0 ? dev.health.reasons.map(r => r.summary).join('; ') : '综合健康状态正常';
    healthBadge = `<button type="button" class="btn-view-health health-badge ${healthMeta.className}" data-id="${escapeHTML(dev.id)}" title="${escapeHTML(reasonTitles)} (${healthMeta.code}，点击查看健康详情)" aria-label="${escapeHTML(healthMeta.label)} (点击查看健康详情)">${healthMeta.label}</button>`;
  }

  const { ipv4, ipv6, html: addrsHTML } = buildDeviceAddressChipsHTML(dev);
  const sshCmd = resolveDeviceSSHCommand(dev, ipv4, ipv6);

  return `
      <tr class="device-table-row" data-id="${escapeHTML(dev.id)}">
        <td>
          <div class="device-table-name-cell">
            <span class="os-icon device-table-os-icon" title="${escapeHTML(osInfo.name)} (${escapeHTML(dev.arch || '')})">${osInfo.icon}</span>
            <div class="device-table-name-meta">
              <div class="device-title-row">
                <a href="#/devices/${encodeURIComponent(dev.id)}/overview" class="device-hostname device-hostname-link ${hasAlias ? 'has-alias' : ''}" title="${escapeHTML(displayName)}（点击查看详情）">${escapeHTML(displayName)}</a>
                ${hasAlias && dev.hostname ? `<span class="device-orig-host font-mono">${escapeHTML(dev.hostname)}</span>` : ''}
              </div>
              <div class="header-badges device-table-badges">
                ${healthBadge}
                <span class="status-badge ${syncMeta.className}" title="${syncMeta.title}">${syncMeta.label}</span>
              </div>
            </div>
          </div>
        </td>
        <td>
          <div class="ip-display-box device-table-addr-list">
            ${addrsHTML}
          </div>
        </td>
        <td>
          <div class="device-table-env">
            <span>${escapeHTML(osInfo.name)} • ${escapeHTML(dev.arch || 'amd64')}</span>
            <span class="device-agent-ver font-mono ${dev.agent_version ? 'is-versioned' : 'text-muted'}">${escapeHTML(dev.agent_version || '待升级')}</span>
          </div>
        </td>
        <td class="device-table-actions-col">
          <div class="device-actions device-table-actions">
            <button type="button" class="btn-ssh-box" data-ssh="${escapeHTML(sshCmd)}" title="点击直接复制 SSH 登录命令" aria-label="复制 SSH 登录命令">
              <span class="ssh-prompt">$</span>
              <span class="ssh-cmd-text">${escapeHTML(sshCmd)}</span>
              <span class="ssh-btn-text">复制</span>
            </button>
            ${!online ? `
            <button type="button" class="btn-wake-device is-offline ${isWaking ? 'is-waking' : ''}" data-id="${escapeHTML(dev.id)}" data-hostname="${escapeHTML(dev.hostname || '')}" data-mac="${escapeHTML(dev.mac || '')}" aria-label="唤醒设备" ${!dev.mac ? 'disabled title="客户端尚未上报 MAC 地址"' : (isWaking ? 'disabled title="正在唤醒中..."' : 'title="发送局域网 WOL 魔术包唤醒设备"')}>
              <span class="wake-icon">${isWaking ? '⏳' : '⚡'}</span>
            </button>
            ` : ''}
            <div class="dropdown-wrapper">
              <button type="button" class="btn-more-actions" data-id="${escapeHTML(dev.id)}" title="更多设备与电源操作" aria-label="更多设备与电源操作" aria-expanded="${state.openDropdownDevID === dev.id ? 'true' : 'false'}">
                <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.5" aria-hidden="true"><circle cx="12" cy="12" r="1.5"/><circle cx="19" cy="12" r="1.5"/><circle cx="5" cy="12" r="1.5"/></svg>
              </button>
              <div class="device-dropdown-menu ${state.openDropdownDevID === dev.id ? 'is-open' : ''}" id="dropdown-${escapeHTML(dev.id)}">
                ${createDeviceActionsMenuHTML(dev, { online, isWaking, isUpgrading, isShuttingDown })}
              </div>
            </div>
          </div>
        </td>
      </tr>
  `;
}

export function createDeviceTableHTML(devices) {
  const rowsHTML = (devices || []).map(renderTableRowHTML).join('');
  return `
    <div class="device-table-wrap">
      <table class="data-table device-table">
        <thead>
          <tr><th>设备</th><th>地址</th><th>系统</th><th class="device-table-actions-col">操作</th></tr>
        </thead>
        <tbody>${rowsHTML}</tbody>
      </table>
    </div>
  `;
}
