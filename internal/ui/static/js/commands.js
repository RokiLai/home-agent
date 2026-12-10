import { apiFetch } from './api.js';
import { state } from './state.js';
import { setHTMLIfChanged } from './utils.js';

const labels = {
  ssh_keys: 'SSH 密钥同步', upgrade: '客户端升级', shutdown: '远程关机',
  github_credentials_sync: 'GitHub 凭据同步', github_credentials_revoke: 'GitHub 凭据撤销',
  wake: '远程唤醒', sync: '配置同步'
};

export function formatCommandKind(kind) {
  return labels[kind] || kind || '未知操作';
}

export function mapCommandStatus(status) {
  if (!status) return '未知状态';
  switch (status) {
    case 'queued': return '排队中';
    case 'dispatching': return '正在下发';
    case 'dispatched': return '已下发';
    case 'accepted': return '设备已接受';
    case 'running': return '执行中';
    case 'succeeded': return '成功';
    case 'failed': return '失败';
    case 'timed_out': return '超时';
    case 'canceled': return '已取消';
    case 'interrupted': return '已中断';
    case 'legacy_untracked': return '旧客户端未关联';
    default: return `未知状态 (${status})`;
  }
}

export function isTerminalCommandStatus(status) {
  return ['succeeded', 'failed', 'timed_out', 'canceled', 'interrupted', 'legacy_untracked'].includes(status);
}

function escapeHTML(value) {
  return String(value ?? '').replace(/[&<>'"]/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;',"'":'&#39;','"':'&quot;'}[c]));
}

let commandsUpdatedListener = null;

export function setCommandsUpdatedListener(fn) {
  commandsUpdatedListener = typeof fn === 'function' ? fn : null;
}

export async function fetchCommands() {
  const body = document.getElementById('commandsTableBody');
  if (!body) return;
  try {
    const res = await apiFetch(`${state.serverHost}/api/v1/commands?limit=100`);
    if (!res.ok) throw new Error(`HTTP ${res.status}`);
    const data = await res.json();
    const commands = data.commands || [];
    state.recentCommands = commands;
    if (commandsUpdatedListener) {
      commandsUpdatedListener(commands);
    }
    const countEl = document.getElementById('commandCount');
    const nextCount = `${commands.length} 条`;
    if (countEl && countEl.textContent !== nextCount) {
      countEl.textContent = nextCount;
    }
    const deviceNameById = new Map(
      (state.devices || []).map(dev => [dev.id, (dev.alias && dev.alias.trim()) || dev.hostname || dev.id])
    );
    const rowsHTML = commands.length ? commands.map(c => {
      const deviceLabel = deviceNameById.get(c.device_id) || c.device_id;
      return `<tr>
      <td data-label="时间">${escapeHTML(new Date(c.created_at).toLocaleString())}</td>
      <td data-label="设备" class="font-mono" title="${escapeHTML(c.device_id)}">${escapeHTML(deviceLabel)}</td>
      <td data-label="类型">${escapeHTML(labels[c.kind] || c.kind)}</td>
      <td data-label="状态"><span class="status-badge" title="${escapeHTML(c.status)}">${escapeHTML(mapCommandStatus(c.status))}</span></td>
      <td data-label="结果">${escapeHTML(c.error_message || (c.status === 'legacy_untracked' ? '旧客户端：结果不可关联' : ''))}</td>
    </tr>`;
    }).join('') : '<tr><td colspan="5">暂无操作记录</td></tr>';
    setHTMLIfChanged(body, rowsHTML);
  } catch (error) {
    setHTMLIfChanged(body, `<tr><td colspan="5">加载失败：${escapeHTML(error.message)}</td></tr>`);
  }
}
