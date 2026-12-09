import { state } from '../state.js';
import { apiFetch } from '../api.js';
import { showToast, escapeHTML } from '../utils.js';
import { requestOpenModal, requestCloseModal } from '../modals.js';
import { getHealthStatusMeta } from './status-labels.js';


export function closeHealthModal() {
  requestCloseModal('deviceHealthModal');
}

export const HEALTH_EVENT_TYPE_LABELS = {
  opened: { text: '异常产生', className: 'status-error' },
  resolved: { text: '已恢复', className: 'status-synced' },
  changed: { text: '状态变更', className: 'status-pending' }
};

export const HEALTH_REASON_CODE_LABELS = {
  device_offline: '设备离线',
  heartbeat_stale: '心跳陈旧',
  device_never_seen: '从未上报',
  agent_version_outdated: '客户端版本过旧',
  agent_version_invalid: '客户端版本非法',
  ssh_sync_failed: 'SSH 密钥同步失败',
  ssh_key_drift: 'SSH 密钥配置漂移',
  ddns_sync_failed: 'DDNS 解析同步失败',
  ddns_no_valid_address: '未检测到有效 IPv6',
  ddns_address_drift: 'DDNS 解析记录漂移',
  ddns_prefix_stale: 'IPv6 网络前缀陈旧',
  upgrade_failed: '自升级执行失败',
  upgrade_not_converged: '自升级未收敛',
  disk_space_low: '磁盘空间不足',
  memory_pressure: '内存压力偏高'
};

export function formatHealthEventType(type) {
  const normalized = (type || '').toLowerCase();
  const entry = HEALTH_EVENT_TYPE_LABELS[normalized];
  if (entry) {
    return { label: entry.text, className: entry.className };
  }
  return {
    label: (type || '').toUpperCase() || 'UNKNOWN',
    className: 'status-secondary'
  };
}

export function formatHealthReasonCode(code) {
  if (!code) return { label: '未知原因', code: '' };
  const label = HEALTH_REASON_CODE_LABELS[code];
  return {
    label: label || code,
    code: code
  };
}

export function renderHealthEventsTimeline(events) {
  if (!events || events.length === 0) {
    return `<div class="text-muted health-timeline-empty">暂无状态变动历史记录。</div>`;
  }
  return events.map(ev => {
    const typeInfo = formatHealthEventType(ev.type);
    const reasonInfo = formatHealthReasonCode(ev.reason_code);
    const timeStr = ev.occurred_at ? new Date(ev.occurred_at).toLocaleTimeString() : '-';
    const showCodeTag = reasonInfo.code && reasonInfo.label !== reasonInfo.code;
    return `
      <div class="health-event-item">
        <div class="health-event-left">
          <span class="status-badge ${typeInfo.className} health-event-badge">${escapeHTML(typeInfo.label)}</span>
          <span class="health-event-title" title="${escapeHTML(reasonInfo.code)}">${escapeHTML(reasonInfo.label)}</span>
          ${showCodeTag ? `<span class="font-mono text-muted health-event-code">(${escapeHTML(reasonInfo.code)})</span>` : ''}
        </div>
        <span class="text-muted health-event-time">${escapeHTML(timeStr)}</span>
      </div>
    `;
  }).join('');
}

let healthModalSeq = 0;

export async function openHealthModal(deviceID, triggerEl) {
  const reqSeq = ++healthModalSeq;
  const d = state.devices.find(dev => dev.id === deviceID);
  if (!d) return;

  if (!requestOpenModal('deviceHealthModal', triggerEl)) return;

  const title = document.getElementById('healthModalTitle');
  const subtitle = document.getElementById('healthModalSubtitle');
  const badge = document.getElementById('healthModalStatusBadge');
  const reasonsList = document.getElementById('healthModalReasonsList');
  const factsGrid = document.getElementById('healthModalFactsGrid');
  const timeline = document.getElementById('healthModalEventsTimeline');

  if (title) title.innerText = d.alias ? `${d.alias} (${d.hostname || d.id})` : (d.hostname || d.id);
  if (subtitle) subtitle.innerText = `设备 ID: ${d.id} • OS: ${d.os || 'unknown'} (${d.arch || ''}) • Agent: ${d.agent_version || '-'}`;

  const h = d.health;
  const status = h ? h.status : 'unknown';
  const healthMeta = getHealthStatusMeta(status);

  if (badge) {
    badge.className = `health-badge ${healthMeta.className}`;
    badge.title = healthMeta.code;
    badge.innerText = healthMeta.shortLabel;
  }

  // Reasons list
  if (reasonsList) {
    if (!h || !h.reasons || h.reasons.length === 0) {
      reasonsList.innerHTML = `<div class="text-muted health-empty-note">该设备当前无活跃异常规则。</div>`;
    } else {
      reasonsList.innerHTML = h.reasons.map(r => `
        <div class="health-reason-card ${r.severity === 'critical' ? 'is-critical' : 'is-warning'}">
          <div class="health-reason-header">
            <span class="font-mono health-reason-code">${escapeHTML(r.code)}</span>
            <span class="health-reason-sev">${escapeHTML(r.severity)}</span>
          </div>
          <div class="health-reason-summary">${escapeHTML(r.summary)}</div>
          ${r.suggested_action ? `<div class="health-reason-action">建议操作: ${escapeHTML(r.suggested_action)}</div>` : ''}
        </div>
      `).join('');
    }
  }

  // Facts Grid
  if (factsGrid) {
    const facts = (h && h.facts) || d.runtime;
    if (!facts) {
      factsGrid.innerHTML = `<div class="text-muted health-facts-empty">该设备尚未上报最小运行指标 (需运行 v0.6.0+ Agent)。</div>`;
    } else {
      const hasMemoryFacts = Number.isFinite(facts.memory_total_bytes)
        && Number.isFinite(facts.memory_available_bytes)
        && facts.memory_total_bytes > 0
        && facts.memory_available_bytes > 0
        && facts.memory_available_bytes <= facts.memory_total_bytes;
      const memTotalMB = hasMemoryFacts ? Math.round(facts.memory_total_bytes / (1024 * 1024)) : 0;
      const memAvailMB = hasMemoryFacts ? Math.round(facts.memory_available_bytes / (1024 * 1024)) : 0;
      const memUsedRatio = hasMemoryFacts ? Math.round(((facts.memory_total_bytes - facts.memory_available_bytes) / facts.memory_total_bytes) * 100) : 0;
      const memoryLabel = hasMemoryFacts ? `内存使用率 (${memUsedRatio}%)` : '内存使用率';
      const memoryValue = hasMemoryFacts ? `${memTotalMB - memAvailMB} / ${memTotalMB} MiB` : '-';

      const hasDiskFacts = Number.isFinite(facts.disk_total_bytes)
        && Number.isFinite(facts.disk_available_bytes)
        && facts.disk_total_bytes > 0
        && facts.disk_available_bytes >= 0
        && facts.disk_available_bytes <= facts.disk_total_bytes;
      const diskTotalGB = hasDiskFacts ? (facts.disk_total_bytes / (1024 * 1024 * 1024)).toFixed(1) : 0;
      const diskAvailGB = hasDiskFacts ? (facts.disk_available_bytes / (1024 * 1024 * 1024)).toFixed(1) : 0;
      const diskUsedRatio = hasDiskFacts && Number(diskTotalGB) > 0 ? Math.round(((facts.disk_total_bytes - facts.disk_available_bytes) / facts.disk_total_bytes) * 100) : 0;
      const diskMountLabel = facts.disk_mount || '/';
      const diskLabel = hasDiskFacts ? `磁盘使用率 [${escapeHTML(diskMountLabel)}] (${diskUsedRatio}%)` : `磁盘使用率 [${escapeHTML(diskMountLabel)}]`;
      const diskValue = hasDiskFacts ? `${(diskTotalGB - diskAvailGB).toFixed(1)} / ${diskTotalGB} GiB` : '-';

      factsGrid.innerHTML = `
        <div>
          <div class="health-fact-label">CPU / 负载</div>
          <div class="health-fact-value">${facts.logical_cpu_count || '-'} 核 • Load: ${facts.load_1 !== undefined && facts.load_1 !== null ? facts.load_1.toFixed(2) : '-'}</div>
        </div>
        <div>
          <div class="health-fact-label">运行时间 (Uptime)</div>
          <div class="health-fact-value">${facts.uptime_seconds ? Math.round(facts.uptime_seconds / 3600) + ' 小时' : '-'}</div>
        </div>
        <div>
          <div class="health-fact-label">${memoryLabel}</div>
          <div class="health-fact-value health-fact-value-compact">${memoryValue}</div>
        </div>
        <div>
          <div class="health-fact-label">${diskLabel}</div>
          <div class="health-fact-value health-fact-value-compact">${diskValue}</div>
        </div>
      `;
    }
  }

  // Timeline
  if (timeline) {
    timeline.innerHTML = `<div class="text-muted">正在加载历史变动记录...</div>`;
    try {
      const res = await apiFetch(`${state.serverHost}/api/v1/devices/${encodeURIComponent(d.id)}/health/events?limit=10`);
      if (reqSeq !== healthModalSeq) return;
      if (res.ok) {
        const data = await res.json();
        if (reqSeq !== healthModalSeq) return;
        const events = data.events || [];
        timeline.innerHTML = renderHealthEventsTimeline(events);
      } else {
        timeline.innerHTML = `<div class="text-muted">无法拉取历史记录</div>`;
      }
    } catch (e) {
      if (reqSeq !== healthModalSeq) return;
      timeline.innerHTML = `<div class="text-muted">加载历史异常: ${escapeHTML(e.message)}</div>`;
    }
  }
}

// ----------------- 设备共享与转移模态框交互 -----------------

