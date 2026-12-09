import { state } from '../state.js';
import { escapeHTML, formatRelativeTime, getOSInfo } from '../utils.js';
import { isSSHPortSaving } from './actions.js';
import { bindGitHubSyncCheckboxes } from './actions-card-events.js';
import { mapCommandStatus } from '../commands.js';
import { isDeviceSynced } from './render.js';
import { getHealthStatusMeta, getSyncStatusMeta } from './status-labels.js';
import { syncTablistSelection, bindCopyChipKeyboard } from '../a11y.js';

function formatDeviceSyncMeta(d) {
  return {
    appliedHashFull: d.applied_hash || '暂无同步 Hash',
    appliedHashShort: d.applied_hash ? d.applied_hash.slice(0, 8) : '-',
    syncUpdatedAt: d.sync_updated_at || '',
    lastSyncText: formatRelativeTime(d.sync_updated_at),
    githubSyncEnabled: Boolean(d.github_sync_enabled),
    githubStatus: d.github_status || ''
  };
}

export function renderDeviceDetailView(deviceId, section = 'overview', options = {}) {
  const container = document.getElementById('deviceDetailContainer');
  const titleEl = document.getElementById('deviceDetailTitle');
  const badgeEl = document.getElementById('deviceDetailBadge');
  if (!container) return;

  const device = (state.devices || []).find(d => d.id === deviceId);
  if (!device) {
    container.innerHTML = `
      <div class="empty-state detail-empty-state">
        <p class="detail-empty-error">未找到该设备或暂无访问权限。</p>
        <p class="text-muted detail-empty-id">设备 ID: ${escapeHTML(deviceId)}</p>
        <a href="#/devices" class="btn btn-secondary mt-3">返回设备列表</a>
      </div>
    `;
    if (titleEl) titleEl.innerText = '设备不存在';
    if (badgeEl) badgeEl.innerHTML = '';
    return;
  }

  const displayName = device.alias ? `${device.alias} (${device.hostname})` : (device.hostname || device.id);
  if (titleEl) titleEl.innerText = displayName;

  const hStatus = (device.health && device.health.status) || 'unknown';
  const healthMeta = getHealthStatusMeta(hStatus);
  if (badgeEl) {
    badgeEl.innerHTML = `<span class="health-badge ${healthMeta.className}" title="${healthMeta.code}">${healthMeta.shortLabel}</span>`;
  }

  const tabLinks = document.querySelectorAll('.detail-tab');
  syncTablistSelection(tabLinks, tab => Boolean(tab.dataset && tab.dataset.section === section));

  // Snapshot active inputs inside container ONLY when staying on the same device & section
  if (!container.dataset) container.dataset = {};
  const prevDeviceId = container.dataset.renderedDeviceId || '';
  const prevSection = container.dataset.renderedSection || '';
  const isSameContext = prevDeviceId === deviceId && prevSection === section;

  const preservedInputs = new Map();
  const activeEl = document.activeElement;
  const isInputFocused = isSameContext && activeEl && container.contains && container.contains(activeEl) && (activeEl.tagName === 'INPUT' || activeEl.tagName === 'TEXTAREA');

  if (!options.resetInputs && isSameContext && typeof container.querySelectorAll === 'function') {
    container.querySelectorAll('input, textarea').forEach(el => {
      const isCheckable = el.type === 'checkbox' || el.type === 'radio';
      const isDirty = isCheckable
        ? Boolean(el.checked) !== Boolean(el.defaultChecked)
        : el.value !== (el.defaultValue ?? '');
      if (el.id && (el === activeEl || isDirty)) {
        preservedInputs.set(el.id, {
          isCheckable,
          checked: Boolean(el.checked),
          value: el.value,
          isFocused: el === activeEl,
          selectionStart: el.selectionStart,
          selectionEnd: el.selectionEnd
        });
      }
    });
  }

  // If this render is triggered by background polling and user is actively interacting with or edited an input:
  if (options.isPolling && (isInputFocused || preservedInputs.size > 0 || isSSHPortSaving(deviceId))) {
    return false;
  }

  if (section === 'health') {
    const reasons = (device.health && device.health.reasons) || [];
    const facts = (device.health && device.health.facts) || device.runtime || null;
    const metrics = (device.health && device.health.metrics) || null;
    let cpu = '未上报';
    if (facts && (facts.logical_cpu_count || (facts.load_1 !== undefined && facts.load_1 !== null))) {
      cpu = `${facts.logical_cpu_count || '-'} 核` + (facts.load_1 !== undefined && facts.load_1 !== null ? ` · Load ${Number(facts.load_1).toFixed(2)}` : '');
    } else if (metrics && metrics.cpu_usage !== undefined) {
      cpu = `${metrics.cpu_usage}%`;
    }

    let mem = '未上报';
    if (facts && Number.isFinite(facts.memory_total_bytes) && Number.isFinite(facts.memory_available_bytes)
      && facts.memory_total_bytes > 0 && facts.memory_available_bytes >= 0 && facts.memory_available_bytes <= facts.memory_total_bytes) {
      const ratio = Math.round(((facts.memory_total_bytes - facts.memory_available_bytes) / facts.memory_total_bytes) * 100);
      const totalMiB = Math.round(facts.memory_total_bytes / (1024 * 1024));
      const usedMiB = totalMiB - Math.round(facts.memory_available_bytes / (1024 * 1024));
      mem = `${ratio}% (${usedMiB} / ${totalMiB} MiB)`;
    } else if (metrics && metrics.mem_usage !== undefined) {
      mem = `${metrics.mem_usage}%`;
    }

    let disk = '';
    if (facts && Number.isFinite(facts.disk_total_bytes) && Number.isFinite(facts.disk_available_bytes)
      && facts.disk_total_bytes > 0 && facts.disk_available_bytes >= 0 && facts.disk_available_bytes <= facts.disk_total_bytes) {
      const ratio = Math.round(((facts.disk_total_bytes - facts.disk_available_bytes) / facts.disk_total_bytes) * 100);
      const totalGiB = (facts.disk_total_bytes / (1024 * 1024 * 1024)).toFixed(1);
      const usedGiB = ((facts.disk_total_bytes - facts.disk_available_bytes) / (1024 * 1024 * 1024)).toFixed(1);
      disk = `${ratio}% (${usedGiB} / ${totalGiB} GiB)`;
    }

    const rawSampledAt = facts?.observed_at || metrics?.sampled_at;
    const sampledAt = rawSampledAt ? new Date(rawSampledAt).toLocaleString() : '未上报';

    container.innerHTML = `
      <div class="detail-section-health">
        <div class="card mb-3">
          <div class="card-header"><strong>当前健康原因与诊断</strong></div>
          <div class="card-body">
            ${reasons.length === 0 ? '<p class="text-success">设备当前各项指标与健康结论正常。</p>' : reasons.map(r => {
              const suggestion = r.suggested_action || r.suggestion;
              return `
              <div class="reason-item detail-reason-item mb-2">
                <div class="detail-reason-title">${escapeHTML(r.summary)}</div>
                ${suggestion ? `<div class="text-muted font-sm">${escapeHTML(suggestion)}</div>` : ''}
              </div>`;
            }).join('')}
          </div>
        </div>
        <div class="card">
          <div class="card-header"><strong>运行指标与采样时间</strong></div>
          <div class="card-body detail-grid">
            <div><span class="text-muted">CPU / 负载:</span> <strong>${escapeHTML(cpu)}</strong></div>
            <div><span class="text-muted">内存使用率:</span> <strong>${escapeHTML(mem)}</strong></div>
            ${disk ? `<div><span class="text-muted">磁盘使用率:</span> <strong>${escapeHTML(disk)}</strong></div>` : ''}
            <div><span class="text-muted">采样时间:</span> <span>${escapeHTML(sampledAt)}</span></div>
          </div>
        </div>
      </div>
    `;
  } else if (section === 'ssh') {
    const isSynced = isDeviceSynced(device);
    const syncMeta = getSyncStatusMeta(isSynced ? 'synced' : (device.sync_status || 'pending'));
    const meta = formatDeviceSyncMeta(device);
    const portArg = device.ssh_port && device.ssh_port !== 22 ? `-p ${device.ssh_port} ` : '';
    const primaryIP = device.preferred_ssh_host || (device.addresses && device.addresses[0]) || device.hostname || '127.0.0.1';
    const sshCmd = device.preferred_ssh_command || `ssh ${portArg}${device.ssh_user || 'root'}@${primaryIP}`;
    const shared = Array.isArray(device.shared_users) ? device.shared_users : [];
    const hasGrantLoader = typeof window !== 'undefined' && typeof window.loadDeviceDetailGrants === 'function';

    container.innerHTML = `
      <div class="detail-section-ssh">
        <div class="card mb-3">
          <div class="card-header"><strong>如何连接与公钥同步</strong></div>
          <div class="card-body detail-grid">
            <div><span class="text-muted">SSH 用户与端口:</span> <span class="font-mono">${escapeHTML(device.ssh_user || 'root')}:${escapeHTML(device.ssh_port || 22)}</span></div>
            <div><span class="text-muted">同步状态:</span> <span class="status-badge ${syncMeta.className}" title="${syncMeta.title}">${syncMeta.label}</span></div>
            <div><span class="text-muted">同步 Hash:</span> <span class="font-mono text-violet" title="${escapeHTML(meta.appliedHashFull)}">${escapeHTML(meta.appliedHashShort)}</span></div>
            <div><span class="text-muted">上次同步:</span> <span class="font-mono device-last-sync" data-sync-updated-at="${escapeHTML(meta.syncUpdatedAt)}">${escapeHTML(meta.lastSyncText)}</span></div>
            <div id="deviceConnectInfoBox" data-device-id="${escapeHTML(device.id)}" class="detail-full-row">
              <span class="text-muted">快捷 SSH 命令:</span>
              <div class="code-box detail-code-box mt-1">
                <code class="font-mono">${escapeHTML(sshCmd)}</code>
                <button class="btn btn-copy" data-ssh="${escapeHTML(sshCmd)}" onclick="copySSHCommand(this)">复制</button>
              </div>
            </div>
            <div id="deviceSyncPreviewPanel" class="sync-preview-panel hidden detail-full-row" data-device-id="${escapeHTML(device.id)}"></div>
          </div>
          <div class="card-footer detail-card-footer mt-3">
            <button class="btn btn-secondary btn-sm btn-detail-sync-preview" data-device-id="${escapeHTML(device.id)}" data-device-hostname="${escapeHTML(device.hostname || '')}" onclick="loadDeviceSyncPreview(this.dataset.deviceId, this.dataset.deviceHostname)">预览同步变更</button>
            <button class="btn btn-primary btn-sm btn-detail-sync" data-device-id="${escapeHTML(device.id)}" data-device-hostname="${escapeHTML(device.hostname || '')}" onclick="handleDetailSync(this.dataset.deviceId, this.dataset.deviceHostname)">立即同步公钥</button>
          </div>
        </div>
        <div class="card mb-3">
          <div class="card-header"><strong>GitHub 凭据同步</strong></div>
          <div class="card-body detail-grid">
            <div class="detail-full-row detail-gh-row">
              <label class="github-sync-toggle" title="为该设备自动生成并注入 GitHub SSH 密钥与 gh 凭据">
                <input type="checkbox" class="gh-sync-check" data-id="${escapeHTML(device.id)}" ${meta.githubSyncEnabled ? 'checked' : ''} ${state.currentUser?.role && state.currentUser.role !== 'owner' ? 'disabled' : ''}>
                <span class="detail-gh-state ${meta.githubSyncEnabled ? 'is-enabled' : 'is-disabled'}">
                  ${meta.githubSyncEnabled ? '已启用自动同步' : '已禁用'}
                </span>
              </label>
              ${meta.githubStatus ? `<span class="badge ${meta.githubStatus === 'synced' ? 'badge-primary' : 'badge-secondary'}">${escapeHTML(meta.githubStatus)}</span>` : ''}
            </div>
          </div>
        </div>
        <div class="card">
          <div class="card-header"><strong>设备共享与访问授权</strong></div>
          <div class="card-body" id="deviceDetailGrantsList" data-device-id="${escapeHTML(device.id)}">
            ${shared.length > 0 ? `
              <div class="shared-users-list">
                ${shared.map(u => `
                  <div class="shared-user-row detail-shared-row">
                    <span>${escapeHTML(u.username || u.user_id)}</span>
                    <span class="badge badge-secondary font-sm">${escapeHTML(u.permission || u.level || 'view')}</span>
                  </div>
                `).join('')}
              </div>
            ` : (hasGrantLoader ? '<p class="text-muted font-sm">正在加载共享授权…</p>' : '<p class="text-muted font-sm">当前设备未向其他用户共享授权。</p>')}
          </div>
        </div>
      </div>
    `;
    bindGitHubSyncCheckboxes(container);
    if (typeof window !== 'undefined' && typeof window.loadDeviceConnectInfo === 'function') {
      window.loadDeviceConnectInfo(device.id);
    }
    if (shared.length === 0 && hasGrantLoader) {
      window.loadDeviceDetailGrants(device.id);
    }
  } else if (section === 'network') {
    const addresses = device.addresses || [];
    const ipv4List = addresses.filter(a => !a.includes(':'));
    const ipv6List = addresses.filter(a => a.includes(':'));

    container.innerHTML = `
      <div class="detail-section-network">
        <div class="card mb-3">
          <div class="card-header"><strong>网络地址与接口</strong></div>
          <div class="card-body detail-grid">
            <div class="detail-full-row">
              <span class="text-muted">IPv4 地址:</span>
              <div class="ip-display-box detail-ip-wrap mt-1">
                ${ipv4List.length ? ipv4List.map(ip => `<span class="ip-chip btn-copy-ip" role="button" tabindex="0" data-ip="${escapeHTML(ip)}" data-copy-msg="已复制 IPv4" onclick="copyToClipboard(this.dataset.ip, '已复制 IPv4')">${escapeHTML(ip)}</span>`).join('') : '<span class="text-muted">无 IPv4 地址</span>'}
              </div>
            </div>
            <div class="detail-full-row">
              <span class="text-muted">IPv6 地址:</span>
              <div class="ip-display-box detail-ip-wrap mt-1">
                ${ipv6List.length ? ipv6List.map(ip => `<span class="ip-chip ip-v6-chip btn-copy-ip" role="button" tabindex="0" data-ip="${escapeHTML(ip)}" data-copy-msg="已复制 IPv6" onclick="copyToClipboard(this.dataset.ip, '已复制 IPv6')">${escapeHTML(ip)}</span>`).join('') : '<span class="text-muted">无 IPv6 地址</span>'}
              </div>
            </div>
            <div><span class="text-muted">物理 MAC:</span> <span class="font-mono">${escapeHTML(device.mac || '未上报')}</span></div>
            ${device.ddns_domain ? `<div><span class="text-muted">DDNS 域名:</span> <span class="font-mono text-indigo">${escapeHTML(device.ddns_domain)}</span></div>` : ''}
          </div>
        </div>
        <div class="card mb-3 domain-bindings-panel" id="deviceDomainBindings" data-device-id="${escapeHTML(device.id)}" data-revision="0">
          <div class="card-header"><strong>DDNS 域名</strong></div>
          <div class="card-body">
            <div id="deviceDomainBindingList" class="domain-binding-list text-muted">读取中…</div>
            <div class="ddns-prefix-policy">
              <label class="font-sm detail-inline-check">
                <input type="checkbox" id="deviceDDNSIgnoreRouterPrefix" ${device.ddns_ignore_router_prefix ? 'checked' : ''} ${device.can_edit_ssh_port === false ? 'disabled' : ''} data-device-id="${escapeHTML(device.id)}" onchange="toggleDeviceDDNSIgnoreRouterPrefix(this.dataset.deviceId, this.checked)">
                独立公网 IPv6（不按家庭路由器前缀过滤）
              </label>
              <span id="deviceDDNSIgnoreRouterPrefixFeedback" class="text-muted font-sm" role="status" aria-live="polite"></span>
            </div>
            <div class="domain-binding-form-row">
              <select id="deviceDomainBindingType" class="form-control domain-binding-type-select" onchange="toggleDeviceDomainBindingType()">
                <option value="AAAA" selected>AAAA</option>
                <option value="CNAME">CNAME</option>
              </select>
              <input id="deviceDomainBindingInput" class="form-control domain-binding-host-input" placeholder="例如 mbp.rokilai.online">
              <button class="btn btn-primary" data-device-id="${escapeHTML(device.id)}" onclick="createDeviceDomainBinding(this.dataset.deviceId)">预检并添加</button>
            </div>
            <div id="deviceDomainBindingCnameFields" style="display:none; gap:8px; margin-top:8px; align-items:center; flex-wrap:wrap;">
              <input id="deviceDomainBindingTargetInput" class="form-control domain-binding-host-input" placeholder="CNAME 目标域名，例如 rokilai.online" value="rokilai.online">
              <label class="font-sm detail-inline-check detail-nowrap">
                <input type="checkbox" id="deviceDomainBindingProxied"> Cloudflare 代理 (小黄云)
              </label>
            </div>
            <p class="text-muted font-sm">禁用或移除绑定不会自动删除 DNS 记录。</p>
          </div>
        </div>
      </div>
    `;
    bindCopyChipKeyboard(container);
    if (typeof window !== 'undefined' && typeof window.loadDeviceDomainBindings === 'function') {
      window.loadDeviceDomainBindings(device.id);
    }
  } else if (section === 'commands') {
    const devCommands = (state.recentCommands || []).filter(c => c.device_id === device.id);

    container.innerHTML = `
      <div class="detail-section-commands">
        <div class="card">
          <div class="card-header"><strong>该设备的操作记录 (${devCommands.length} 条)</strong></div>
          <div class="card-body">
            ${devCommands.length === 0 ? '<p class="text-muted">暂无该设备的操作记录。</p>' : `
              <table class="data-table detail-commands-table">
                <thead>
                  <tr>
                    <th>时间</th>
                    <th>操作类型</th>
                    <th>状态</th>
                    <th>结果</th>
                  </tr>
                </thead>
                <tbody>
                  ${devCommands.map(c => `
                    <tr>
                      <td data-label="时间">${escapeHTML(new Date(c.created_at).toLocaleString())}</td>
                      <td data-label="操作类型">${escapeHTML(c.kind)}</td>
                      <td data-label="状态"><span class="status-badge">${escapeHTML(mapCommandStatus(c.status))}</span></td>
                      <td data-label="结果">${escapeHTML(c.error_message || (c.status === 'legacy_untracked' ? '旧客户端未关联' : '-'))}</td>
                    </tr>
                  `).join('')}
                </tbody>
              </table>
            `}
          </div>
        </div>
      </div>
    `;
  } else if (section === 'settings') {
    container.innerHTML = `
      <div class="detail-section-settings">
        <div class="card mb-3">
          <div class="card-header"><strong>设备基本设置</strong></div>
          <div class="card-body detail-grid">
            <div><span class="text-muted">当前备注名:</span> <strong>${escapeHTML(device.alias || '未设置')}</strong></div>
            <div><span class="text-muted">归属账号</span> <span class="font-mono text-indigo">${escapeHTML(device.owner_username || device.owner_user_id || '系统默认')}</span></div>
          </div>
        </div>
        <div class="card mb-3 ssh-port-settings">
          <div class="card-header"><strong>SSH 连接端口</strong></div>
          <div class="card-body">
            <p>当前有效端口：<strong id="sshPortEffective">${escapeHTML(device.ssh_port || 22)}</strong> · ${device.ssh_port_override ? '手动设置' : '客户端上报'}</p>
            <p>最近上报端口：${escapeHTML(device.ssh_port_reported || device.ssh_port || 22)}</p>
            ${device.can_edit_ssh_port === true ? `
              <div class="ssh-port-controls">
                <label for="sshPortInput">连接端口</label>
                <input id="sshPortInput" class="form-control" type="number" min="1" max="65535" step="1" value="${escapeHTML(device.ssh_port || 22)}" aria-describedby="sshPortHelp sshPortFeedback">
                <button id="sshPortSave" class="btn btn-primary" ${isSSHPortSaving(deviceId) ? 'disabled' : ''} data-device-id="${escapeHTML(device.id)}" onclick="saveSSHPort(this.dataset.deviceId)">保存端口</button>
                <button id="sshPortRestore" class="btn btn-secondary" ${!device.ssh_port_override || isSSHPortSaving(deviceId) ? 'disabled' : ''} data-device-id="${escapeHTML(device.id)}" onclick="saveSSHPort(this.dataset.deviceId, true)">恢复上报值</button>
              </div>
              <p id="sshPortFeedback" role="status" aria-live="polite"></p>
            ` : '<p class="text-muted">当前权限仅可查看端口设置。</p>'}
            <p id="sshPortHelp" class="text-muted font-sm">仅设置连接目标端口，不修改设备 SSH 服务配置；也用于服务端主动 SSH 连接。</p>
          </div>
        </div>
        <div class="card danger-zone">
          <div class="card-header danger-zone-header"><strong>危险区域与电源管理</strong></div>
          <div class="card-body danger-zone-body">
            <div class="danger-zone-row">
              <div>
                <div class="danger-zone-title">远程关闭设备</div>
                <div class="text-muted font-sm">通过 Agent 发送系统关机信号，关机后将断开连接。</div>
              </div>
              <button class="btn btn-warning btn-detail-shutdown" data-device-id="${escapeHTML(device.id)}" data-device-hostname="${escapeHTML(device.hostname || '')}" onclick="handleDetailShutdown(this.dataset.deviceId, this.dataset.deviceHostname)">远程关机</button>
            </div>
            <div class="danger-zone-row danger-zone-divider">
              <div>
                <div class="danger-zone-title danger-zone-title-critical">移除此设备</div>
                <div class="text-muted font-sm">从控制平面注销该受管节点，注销后设备凭据将失效。</div>
              </div>
              <button class="btn btn-danger btn-detail-remove" data-device-id="${escapeHTML(device.id)}" data-device-hostname="${escapeHTML(device.hostname || '')}" onclick="handleDetailRemove(this.dataset.deviceId, this.dataset.deviceHostname)">移除此设备</button>
            </div>
          </div>
        </div>
      </div>
    `;
  } else {
    // Overview (default)
    const osInfo = getOSInfo(device.os);
    const meta = formatDeviceSyncMeta(device);
    const ips = (device.addresses || []).join(', ') || '未上报';
    const reasons = (device.health && device.health.reasons) || [];
    const reasonsSummary = reasons.length > 0 ? reasons.map(r => r.summary).join('; ') : '正常';

    container.innerHTML = `
      <div class="detail-section-overview">
        <div class="card mb-3">
          <div class="card-header"><strong>设备概览</strong></div>
          <div class="card-body detail-grid">
            <div><span class="text-muted">主机名:</span> <span class="font-mono">${escapeHTML(device.hostname || '-')}</span></div>
            <div><span class="text-muted">设备 ID:</span> <span class="font-mono">${escapeHTML(device.id)}</span></div>
            <div><span class="text-muted">物理 MAC:</span> <span class="font-mono">${escapeHTML(device.mac || '未上报')}</span></div>
            <div><span class="text-muted">操作系统:</span> <span>${escapeHTML(osInfo.name)} (${escapeHTML(device.arch || '-')})</span></div>
            <div><span class="text-muted">IP 地址:</span> <span>${escapeHTML(ips)}</span></div>
            <div><span class="text-muted">SSH 用户:</span> <span class="font-mono">${escapeHTML(device.ssh_user || 'root')}:${escapeHTML(device.ssh_port || 22)}</span></div>
            <div><span class="text-muted">Agent 版本:</span> <span class="font-mono">${escapeHTML(device.agent_version || '待升级')}</span></div>
            <div><span class="text-muted">健康状态:</span> <span>${escapeHTML(reasonsSummary)}</span></div>
            <div><span class="text-muted">归属账号:</span> <span class="font-mono text-indigo">${escapeHTML(device.owner_username || device.owner_user_id || '系统默认')}</span></div>
            <div><span class="text-muted">同步 Hash:</span> <span class="font-mono text-violet" title="${escapeHTML(meta.appliedHashFull)}">${escapeHTML(meta.appliedHashShort)}</span></div>
            <div><span class="text-muted">上次同步:</span> <span class="font-mono device-last-sync" data-sync-updated-at="${escapeHTML(meta.syncUpdatedAt)}">${escapeHTML(meta.lastSyncText)}</span></div>
          </div>
        </div>
      </div>
    `;
  }

  container.dataset.renderedDeviceId = deviceId;
  container.dataset.renderedSection = section;

  if (preservedInputs.size > 0) {
    preservedInputs.forEach((saved, id) => {
      const el = document.getElementById(id);
      if (el) {
        if (saved.isCheckable) {
          el.checked = saved.checked;
        } else {
          el.value = saved.value;
        }
        if (saved.isFocused) {
          el.focus?.();
          if (typeof saved.selectionStart === 'number' && typeof saved.selectionEnd === 'number') {
            el.setSelectionRange?.(saved.selectionStart, saved.selectionEnd);
          }
        }
      }
    });
  }
  return true;
}
