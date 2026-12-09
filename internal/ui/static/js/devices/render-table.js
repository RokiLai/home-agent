import { state } from '../state.js';
import { escapeHTML, getOSInfo, filterAndClassifyIPs } from '../utils.js';
import { getDeviceSyncStatus, isDeviceOnline } from './render.js';
import { getHealthStatusMeta, getSyncStatusMeta } from './status-labels.js';
import { createDeviceActionsMenuHTML } from './render-card.js';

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
    healthBadge = `<button class="btn-view-health health-badge ${healthMeta.className}" data-id="${escapeHTML(dev.id)}" title="${escapeHTML(reasonTitles)} (${healthMeta.code}，点击查看健康详情)" aria-label="${escapeHTML(healthMeta.label)} (点击查看健康详情)">${healthMeta.label}</button>`;
  }

  const { ipv4, ipv6 } = filterAndClassifyIPs(dev.addresses);
  const primaryIPv4 = ipv4[0] || '';
  const primaryIPv6 = ipv6[0] || '';
  const mainTargetIP = dev.preferred_ssh_host || primaryIPv4 || primaryIPv6 || (dev.addresses && dev.addresses[0]) || '127.0.0.1';
  const sshUser = dev.ssh_user || 'root';
  const sshPort = dev.ssh_port || 22;
  const sshCmd = dev.preferred_ssh_command || (sshPort === 22 ? `ssh ${sshUser}@${mainTargetIP}` : `ssh -p ${sshPort} ${sshUser}@${mainTargetIP}`);

  const addrParts = [];
  if (primaryIPv4) {
    addrParts.push(`<span class="ip-chip btn-copy-ip" data-ip="${escapeHTML(primaryIPv4)}" data-copy-msg="IP 已复制" title="点击复制 IPv4: ${escapeHTML(primaryIPv4)}" role="button" tabindex="0" aria-label="点击复制 IPv4">${escapeHTML(primaryIPv4)}</span>`);
    if (ipv4.length > 1) {
      addrParts.push(`<button class="ip-more-btn btn-view-ips" data-id="${escapeHTML(dev.id)}" data-type="IPv4" title="查看全部 ${ipv4.length} 个 IPv4">+${ipv4.length - 1}</button>`);
    }
  }
  if (primaryIPv6) {
    addrParts.push(`<span class="ip-chip ip-v6-chip btn-copy-ip" data-ip="${escapeHTML(primaryIPv6)}" data-copy-msg="IP 已复制" title="点击复制 IPv6: ${escapeHTML(primaryIPv6)}" role="button" tabindex="0" aria-label="点击复制 IPv6">${escapeHTML(primaryIPv6)}</span>`);
  }
  if (dev.ddns_domain) {
    addrParts.push(`<span class="ip-chip ip-chip-ddns btn-copy-ip" data-ip="${escapeHTML(dev.ddns_domain)}" data-copy-msg="DDNS 域名已复制" title="点击复制 DDNS 域名" role="button" tabindex="0" aria-label="点击复制 DDNS 域名">${escapeHTML(dev.ddns_domain)}</span>`);
  }

  return `
      <tr class="device-table-row" data-id="${escapeHTML(dev.id)}">
        <td>
          <div class="device-table-name-cell">
            <span class="os-icon device-table-os-icon" title="${escapeHTML(osInfo.name)} (${escapeHTML(dev.arch || '')})">${osInfo.icon}</span>
            <div class="device-table-name-meta">
              <div class="device-title-row">
                <a href="#/devices/${encodeURIComponent(dev.id)}/overview" class="device-hostname device-hostname-link ${hasAlias ? 'has-alias' : ''}" title="${escapeHTML(displayName)}（点击查看详情）">${escapeHTML(displayName)}</a>
                <button class="btn-rename-device" data-id="${escapeHTML(dev.id)}" data-hostname="${escapeHTML(dev.hostname || '')}" data-alias="${escapeHTML(dev.alias || '')}" data-mac="${escapeHTML(dev.mac || '')}" title="修改设备备注名" aria-label="修改设备备注名">
                  <svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2"><path d="M12 20h9"/><path d="M16.5 3.5a2.121 2.121 0 0 1 3 3L7 19l-4 1 1-4L16.5 3.5z"/></svg>
                </button>
              </div>
              <div class="device-id-tag font-mono" title="${escapeHTML(dev.id)}">${hasAlias && dev.hostname ? `${escapeHTML(dev.hostname)} · ` : ''}${escapeHTML(dev.id)}</div>
            </div>
          </div>
        </td>
        <td>
          <div class="header-badges device-table-badges">
            ${healthBadge}
            <span class="status-badge ${syncMeta.className}" title="${syncMeta.title}">${syncMeta.label}</span>
          </div>
        </td>
        <td>
          <div class="ip-display-box device-table-addr-list">
            ${addrParts.length > 0 ? addrParts.join('') : '<span class="detail-value text-muted ip-none">暂无地址</span>'}
          </div>
        </td>
        <td>
          <div class="device-table-env">
            <span>${escapeHTML(osInfo.name)} • ${escapeHTML(dev.arch || 'amd64')}</span>
            <span class="device-agent-ver font-mono ${dev.agent_version ? 'text-indigo' : 'text-muted'}">${escapeHTML(dev.agent_version || '待升级')}</span>
          </div>
        </td>
        <td class="device-table-actions-col">
          <div class="device-actions device-table-actions">
            <button class="btn-ssh-box" data-ssh="${escapeHTML(sshCmd)}" title="点击直接复制 SSH 登录命令" aria-label="复制 SSH 登录命令">
              <span class="ssh-prompt">$</span>
              <span class="ssh-cmd-text">${escapeHTML(sshCmd)}</span>
              <span class="ssh-btn-text">复制</span>
            </button>
            ${online ? `
            <a href="#/devices/${encodeURIComponent(dev.id)}/overview" class="btn-card-detail" title="查看设备运行概览与诊断详情" aria-label="查看设备详情">
              <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true">
                <circle cx="12" cy="12" r="10"/>
                <line x1="12" y1="16" x2="12" y2="12"/>
                <line x1="12" y1="8" x2="12.01" y2="8"/>
              </svg>
              <span>详情</span>
            </a>
            ` : `
            <button class="btn-wake-device is-offline ${isWaking ? 'is-waking' : ''}" data-id="${escapeHTML(dev.id)}" data-hostname="${escapeHTML(dev.hostname || '')}" data-mac="${escapeHTML(dev.mac || '')}" aria-label="唤醒设备" ${!dev.mac ? 'disabled title="客户端尚未上报 MAC 地址"' : (isWaking ? 'disabled title="正在唤醒中..."' : 'title="发送局域网 WOL 魔术包唤醒设备"')}>
              <span class="wake-icon">${isWaking ? '⏳' : '⚡'}</span>
            </button>
            `}
            <div class="dropdown-wrapper">
              <button class="btn-more-actions" data-id="${escapeHTML(dev.id)}" title="更多设备与电源操作" aria-label="更多设备与电源操作" aria-expanded="${state.openDropdownDevID === dev.id ? 'true' : 'false'}">
                <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.5"><circle cx="12" cy="12" r="1.5"/><circle cx="19" cy="12" r="1.5"/><circle cx="5" cy="12" r="1.5"/></svg>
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
          <tr><th>设备</th><th>状态</th><th>主地址</th><th>环境</th><th class="device-table-actions-col">快捷操作</th></tr>
        </thead>
        <tbody>${rowsHTML}</tbody>
      </table>
    </div>
  `;
}
