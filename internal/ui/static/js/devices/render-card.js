import { state } from '../state.js';
import { escapeHTML, getOSInfo, filterAndClassifyIPs } from '../utils.js';
import { getDeviceSyncStatus, isDeviceOnline } from './render.js';
import { getHealthStatusMeta, getSyncStatusMeta } from './status-labels.js';

export function createDeviceActionsMenuHTML(d, { online, isWaking = false, isUpgrading, isShuttingDown }) {
  const wakeMenuItem = online ? `
              <button class="dropdown-item btn-wake-device btn-menu-wake is-online ${isWaking ? 'is-waking' : ''}"
                      data-id="${escapeHTML(d.id)}"
                      data-hostname="${escapeHTML(d.hostname || '')}"
                      data-mac="${escapeHTML(d.mac || '')}"
                      ${!d.mac ? 'disabled title="客户端尚未上报 MAC 地址"' : (isWaking ? 'disabled title="正在唤醒中..."' : 'title="发送局域网 WOL 魔术包"')}>
                <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2">
                  <polygon points="13 2 3 14 12 14 11 22 21 10 12 10 13 2"/>
                </svg>
                <span>${isWaking ? '正在发送唤醒...' : '发送 WOL 唤醒'}</span>
              </button>` : '';
  return `
              <a href="#/devices/${encodeURIComponent(d.id)}/overview" class="dropdown-item btn-view-detail">
                <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2">
                  <circle cx="12" cy="12" r="10"/>
                  <line x1="12" y1="16" x2="12" y2="12"/>
                  <line x1="12" y1="8" x2="12.01" y2="8"/>
                </svg>
                <span>查看详情</span>
              </a>
              <button class="dropdown-item btn-sync-device btn-menu-sync" data-id="${escapeHTML(d.id)}" data-hostname="${escapeHTML(d.hostname || '')}">
                <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2">
                  <path d="M21.5 2v6h-6M21.34 15.57a10 10 0 1 1-.57-8.38l5.67-5.67"/>
                </svg>
                <span>立即同步密钥</span>
              </button>
              <button class="dropdown-item btn-upgrade-device btn-menu-upgrade ${isUpgrading ? 'is-upgrading' : ''}"
                      data-id="${escapeHTML(d.id)}"
                      data-hostname="${escapeHTML(d.hostname || '')}"
                      ${isUpgrading ? 'disabled' : ''}>
                <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" class="${isUpgrading ? 'spinning' : ''}">
                  <path d="M12 19V5M5 12l7-7 7 7"/>
                </svg>
                <span>${isUpgrading ? '正在自升级...' : '客户端自升级'}</span>
              </button>
              <div class="dropdown-divider"></div>
              <button class="dropdown-item btn-share-device btn-menu-share" data-id="${escapeHTML(d.id)}" data-hostname="${escapeHTML(d.hostname || '')}">
                <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2">
                  <circle cx="18" cy="5" r="3"/>
                  <circle cx="6" cy="12" r="3"/>
                  <circle cx="18" cy="19" r="3"/>
                  <line x1="8.59" y1="13.51" x2="15.42" y2="17.49"/>
                  <line x1="15.41" y1="6.51" x2="8.59" y2="10.49"/>
                </svg>
                <span>共享与授权管理</span>
              </button>
              <button class="dropdown-item btn-transfer-device btn-menu-transfer" data-id="${escapeHTML(d.id)}" data-hostname="${escapeHTML(d.hostname || '')}">
                <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2">
                  <polyline points="17 1 21 5 17 9"/>
                  <path d="M3 11V9a4 4 0 0 1 4-4h14"/>
                  <polyline points="7 23 3 19 7 15"/>
                  <path d="M21 13v2a4 4 0 0 1-4 4H3"/>
                </svg>
                <span>转移设备所有权</span>
              </button>
              <div class="dropdown-divider"></div>
              ${wakeMenuItem}
              <button class="dropdown-item is-warning btn-shutdown-device btn-menu-shutdown ${!online ? 'is-offline' : ''} ${isShuttingDown ? 'is-shutting-down' : ''}"
                      data-id="${escapeHTML(d.id)}"
                      data-hostname="${escapeHTML(d.hostname || '')}"
                      data-alias="${escapeHTML(d.alias || '')}"
                      ${!online ? 'disabled' : (isShuttingDown ? 'disabled' : '')}>
                <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2">
                  <path d="M18.36 6.64a9 9 0 1 1-12.73 0"/>
                  <line x1="12" y1="2" x2="12" y2="12"/>
                </svg>
                <span>${isShuttingDown ? '正在关机...' : '远程关闭设备'}</span>
              </button>
              <button class="dropdown-item is-danger btn-del btn-menu-del" data-id="${escapeHTML(d.id)}" data-hostname="${escapeHTML(d.hostname || '')}" data-alias="${escapeHTML(d.alias || '')}">
                <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2">
                  <polyline points="3 6 5 6 21 6"/>
                  <path d="M19 6v14a2 2 0 0 1-2 2H7a2 2 0 0 1-2-2V6m3 0V4a2 2 0 0 1 2-2h4a2 2 0 0 1 2 2v2"/>
                </svg>
                <span>移除此设备</span>
              </button>
  `;
}

export function createDeviceCardHTML(d) {
  const online = isDeviceOnline(d);
  const hasAlias = Boolean(d.alias && d.alias.trim());
  const displayName = hasAlias ? d.alias.trim() : (d.hostname || d.id);
  const origHostDesc = hasAlias && d.hostname ? `(${d.hostname})` : '';
  const osInfo = getOSInfo(d.os);
  const isWaking = state.wakingDevices.has(d.id);
  const isUpgrading = state.upgradingDevices.has(d.id);
  const isShuttingDown = state.shuttingDownDevices.has(d.id);

  // Sync status badge
  const syncMeta = getSyncStatusMeta(getDeviceSyncStatus(d));

  // IP classification
  const { ipv4, ipv6 } = filterAndClassifyIPs(d.addresses);
  const primaryIPv4 = ipv4.length > 0 ? ipv4[0] : '';
  const primaryIPv6 = ipv6.length > 0 ? ipv6[0] : '';
  const mainTargetIP = d.preferred_ssh_host || primaryIPv4 || primaryIPv6 || (d.addresses && d.addresses[0]) || '127.0.0.1';

  // SSH target and command
  const sshUser = d.ssh_user || 'root';
  const sshPort = d.ssh_port || 22;
  const sshCmd = d.preferred_ssh_command || (sshPort === 22 ? `ssh ${sshUser}@${mainTargetIP}` : `ssh -p ${sshPort} ${sshUser}@${mainTargetIP}`);

  // Health status badge
  let healthBadge = '';
  if (d.health) {
    const hStatus = d.health.status || 'unknown';
    const reasonsCount = d.health.reasons ? d.health.reasons.length : 0;
    const healthMeta = getHealthStatusMeta(hStatus, reasonsCount);
    const reasonTitles = reasonsCount > 0 ? d.health.reasons.map(r => r.summary).join('; ') : '综合健康状态正常';
    healthBadge = `
      <button class="btn-view-health health-badge ${healthMeta.className}" data-id="${escapeHTML(d.id)}" title="${escapeHTML(reasonTitles)} (${healthMeta.code}，点击查看健康详情)" aria-label="${escapeHTML(healthMeta.label)} (点击查看健康详情)">
        ${healthMeta.label}
      </button>
    `;
  }

  return `
    <div class="device-card" data-id="${escapeHTML(d.id)}">
      <div>
        <!-- Top Header -->
        <div class="device-card-header">
          <div class="device-host-info">
            <div class="os-icon" title="${escapeHTML(osInfo.name)} (${escapeHTML(d.arch || '')})">${osInfo.icon}</div>
            <div class="device-title-area">
              <div class="device-title-row">
                <a href="#/devices/${encodeURIComponent(d.id)}/overview" class="device-hostname device-hostname-link ${hasAlias ? 'has-alias' : ''}" title="${escapeHTML(displayName)}（点击查看详情）">${escapeHTML(displayName)}</a>
                <button class="btn-rename-device" data-id="${escapeHTML(d.id)}" data-hostname="${escapeHTML(d.hostname || '')}" data-alias="${escapeHTML(d.alias || '')}" data-mac="${escapeHTML(d.mac || '')}" title="修改设备备注名" aria-label="修改设备备注名">
                  <svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2">
                    <path d="M12 20h9"/>
                    <path d="M16.5 3.5a2.121 2.121 0 0 1 3 3L7 19l-4 1 1-4L16.5 3.5z"/>
                  </svg>
                </button>
              </div>
              <div class="device-id-tag font-mono" title="${escapeHTML(d.id)}">
                ${origHostDesc ? `<span class="device-orig-host">${escapeHTML(origHostDesc)}</span> ` : ''}${escapeHTML(d.id)}
              </div>
            </div>
          </div>
          <div class="header-badges">
            ${healthBadge}
            <span class="status-badge ${syncMeta.className}" title="${syncMeta.title}">
              ${syncMeta.label}
            </span>
          </div>
        </div>

        <!-- Body Details -->
        <div class="device-details">
          <!-- IPv4 Row -->
          <div class="detail-row">
            <span class="ip-type-badge badge-ipv4">IPv4</span>
            <div class="ip-display-box">
              ${primaryIPv4 ? `
                <span class="ip-chip btn-copy-ip" data-ip="${escapeHTML(primaryIPv4)}" data-copy-msg="IP 已复制" title="点击复制 IPv4: ${escapeHTML(primaryIPv4)}" role="button" tabindex="0" aria-label="点击复制 IPv4">${escapeHTML(primaryIPv4)}</span>
                ${ipv4.length > 1 ? `<button class="ip-more-btn btn-view-ips" data-id="${escapeHTML(d.id)}" data-type="IPv4" title="查看全部 ${ipv4.length} 个 IPv4" aria-label="查看全部 ${ipv4.length} 个 IPv4">+${ipv4.length - 1}</button>` : ''}
              ` : `<span class="detail-value text-muted ip-none">无局域网 IPv4</span>`}
            </div>
          </div>

          <!-- IPv6 Row -->
          <div class="detail-row">
            <span class="ip-type-badge badge-ipv6">IPv6</span>
            <div class="ip-display-box">
              ${primaryIPv6 ? `
                <span class="ip-chip ip-v6-chip btn-copy-ip" data-ip="${escapeHTML(primaryIPv6)}" data-copy-msg="IP 已复制" title="点击复制 IPv6: ${escapeHTML(primaryIPv6)}" role="button" tabindex="0" aria-label="点击复制 IPv6">${escapeHTML(primaryIPv6)}</span>
                ${ipv6.length > 1 ? `<button class="ip-more-btn btn-view-ips" data-id="${escapeHTML(d.id)}" data-type="IPv6" title="查看全部 ${ipv6.length} 个 IPv6" aria-label="查看全部 ${ipv6.length} 个 IPv6">+${ipv6.length - 1}</button>` : ''}
              ` : `<span class="detail-value text-muted ip-none">无公网 IPv6</span>`}
            </div>
          </div>

          <!-- DDNS Domain (Optional) -->
          ${d.ddns_domain ? `
          <div class="detail-row">
            <span class="detail-label">DDNS 域名</span>
            <div class="ip-display-box">
              <span class="ip-chip ip-chip-ddns btn-copy-ip" data-ip="${escapeHTML(d.ddns_domain)}" data-copy-msg="DDNS 域名已复制" title="点击复制 DDNS 域名" role="button" tabindex="0" aria-label="点击复制 DDNS 域名">${escapeHTML(d.ddns_domain)}</span>
            </div>
          </div>
          ` : ''}

          <!-- System, Architecture & Agent Version -->
          <div class="detail-row">
            <span class="detail-label">环境</span>
            <div class="device-env-meta">
              <span class="detail-value">${escapeHTML(osInfo.name)} • ${escapeHTML(d.arch || 'amd64')}</span>
              <span class="device-agent-ver font-mono ${d.agent_version ? 'text-indigo' : 'text-muted'}">${escapeHTML(d.agent_version || '待升级')}</span>
            </div>
          </div>
        </div>
      </div>

      <div>
        <!-- Bottom Action Buttons -->
        <div class="device-actions">
          <!-- Fast SSH Box -->
          <button class="btn-ssh-box" data-ssh="${escapeHTML(sshCmd)}" title="点击直接复制 SSH 登录命令" aria-label="复制 SSH 登录命令">
            <span class="ssh-prompt">$</span>
            <span class="ssh-cmd-text">${escapeHTML(sshCmd)}</span>
            <span class="ssh-btn-text">
              <svg width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2">
                <rect x="9" y="9" width="13" height="13" rx="2" ry="2"/>
                <path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1"/>
              </svg>
              复制
            </span>
          </button>

          <!-- Primary Context Action: Online -> Detail, Offline -> WOL Wake -->
          ${online ? `
          <a href="#/devices/${encodeURIComponent(d.id)}/overview" class="btn-card-detail" title="查看设备运行概览与诊断详情" aria-label="查看设备详情">
            <svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true">
              <circle cx="12" cy="12" r="10"/>
              <line x1="12" y1="16" x2="12" y2="12"/>
              <line x1="12" y1="8" x2="12.01" y2="8"/>
            </svg>
            <span>详情</span>
          </a>
          ` : `
          <button class="btn-wake-device is-offline ${isWaking ? 'is-waking' : ''}"
                  data-id="${escapeHTML(d.id)}"
                  data-hostname="${escapeHTML(d.hostname || '')}"
                  data-mac="${escapeHTML(d.mac || '')}"
                  aria-label="唤醒设备"
                  ${!d.mac ? 'disabled title="客户端尚未上报 MAC 地址"' : (isWaking ? 'disabled title="正在唤醒中..."' : 'title="发送局域网 WOL 魔术包唤醒设备"')}>
            <span class="wake-icon">${isWaking ? '⏳' : '⚡'}</span>
            <span>${isWaking ? '唤醒中' : '唤醒'}</span>
          </button>
          `}

          <!-- More Actions Dropdown Wrapper -->
          <div class="dropdown-wrapper">
            <button class="btn-more-actions" data-id="${escapeHTML(d.id)}" title="更多设备与电源操作" aria-label="更多设备与电源操作" aria-expanded="${state.openDropdownDevID === d.id ? 'true' : 'false'}">
              <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.5">
                <circle cx="12" cy="12" r="1.5"/>
                <circle cx="19" cy="12" r="1.5"/>
                <circle cx="5" cy="12" r="1.5"/>
              </svg>
            </button>
            <div class="device-dropdown-menu ${state.openDropdownDevID === d.id ? 'is-open' : ''}" id="dropdown-${escapeHTML(d.id)}">
              ${createDeviceActionsMenuHTML(d, { online, isWaking, isUpgrading, isShuttingDown })}
            </div>
          </div>
        </div>
      </div>
    </div>
  `;
}
