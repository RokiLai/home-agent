import { state } from './state.js';
import { showToast } from './utils.js';
import { apiFetch } from './api.js';
import { openConfirmModal } from './confirm-modal.js';

function versionStateText(channel) {
  if (!channel || channel.status === 'unknown') return '尚无可信结果';
  if (channel.status === 'checking') return '检查中';
  if (channel.status === 'stale') return `结果已过期${channel.error_message ? `：${channel.error_message}` : ''}`;
  if (channel.status === 'error') return `检查失败${channel.error_message ? `：${channel.error_message}` : ''}`;
  if (channel.update_state === 'update_available') return '发现新版本';
  if (channel.update_state === 'current') return '已是最新';
  return 'Release 可用';
}

function checkedAtText(value) {
  return value ? new Date(value).toLocaleString() : '-';
}

let lastValidVersionStatus = null;

export function renderVersionStatus(data) {
  const server = data?.server || {};
  const agent = data?.agent || {};
  if (data && (server.current_version || server.status === 'available' || agent.status === 'available')) {
    lastValidVersionStatus = data;
  }
  const setText = (id, value) => {
    const el = document.getElementById(id);
    if (el) el.textContent = value;
  };
  setText('serverCurrentVersion', server.current_version || '未知');
  setText('aboutServerVersion', server.current_version || '未知');
  setText('serverLatestVersion', server.latest_version || '未知');
  setText('serverVersionState', versionStateText(server));
  setText('serverVersionCheckedAt', checkedAtText(server.checked_at));
  setText('agentLatestVersion', agent.latest_version || '未知');
  setText('agentVersionState', versionStateText(agent));
  setText('agentVersionCheckedAt', checkedAtText(agent.checked_at));
  const summary = agent.device_summary || {};
  setText('agentUpdateSummary', `可升级 ${summary.update_available || 0}，离线 ${summary.offline || 0}，制品不可用 ${summary.artifact_unavailable || 0}`);
  setText('agentBatchVersionSummary', agent.latest_version ? `Agent ${agent.latest_version} · 可升级 ${summary.update_available || 0}` : 'Agent 版本不可用');

  const isNonOwner = Boolean(state.currentUser && state.currentUser.role && state.currentUser.role !== 'owner');
  const upgradeBtn = document.getElementById('serverUpgradeBtn');
  const upgradeHint = document.getElementById('serverUpgradeHint');
  let disabledReason = '';
  if (isNonOwner) {
    disabledReason = '仅系统所有者可执行服务端自升级';
  } else if (server.status !== 'available') {
    disabledReason = '暂未获取到可用的服务端发布信息，请先检查更新';
  } else if (server.update_state !== 'update_available') {
    disabledReason = '当前服务端已是最新版本，无需升级';
  } else if (server.upgrade_supported !== true) {
    disabledReason = '尚未安装独立恢复监督器，服务端自升级保持禁用';
  }
  if (upgradeBtn) {
    upgradeBtn.disabled = Boolean(disabledReason);
    upgradeBtn.title = disabledReason;
  }
  if (upgradeHint) {
    upgradeHint.textContent = disabledReason;
    if (upgradeHint.classList) {
      if (disabledReason) upgradeHint.classList.remove('hidden');
      else upgradeHint.classList.add('hidden');
    }
  }
  const releaseLink = document.getElementById('serverReleaseLink');
  if (releaseLink) {
    releaseLink.hidden = !server.release_url;
    releaseLink.href = server.release_url || '#';
  }
}

export async function loadVersionStatus(force = false) {
  const refreshBtn = document.getElementById('versionRefreshBtn');
  if (!refreshBtn) return;
  refreshBtn.disabled = true;
  refreshBtn.textContent = '检查中...';
  try {
    const suffix = force ? '?refresh=true' : '';
    const res = await apiFetch(`${state.serverHost}/api/v2/system/version-status${suffix}`);
    if (!res.ok) throw new Error(`HTTP ${res.status}`);
    renderVersionStatus(await res.json());
  } catch (err) {
    if (lastValidVersionStatus) {
      renderVersionStatus(lastValidVersionStatus);
      const isRateLimited = String(err.message || '').includes('429');
      showToast(isRateLimited ? '版本检查过于频繁，请稍后再试' : `检查更新失败：${err.message}`, isRateLimited ? 'warn' : 'error');
    } else {
      renderVersionStatus({ server: { status: 'error', error_message: err.message }, agent: { status: 'error', error_message: err.message } });
    }
  } finally {
    refreshBtn.disabled = false;
    refreshBtn.textContent = '检查更新';
  }
}

export async function monitorServerUpgradeOperation(operationId, options = {}) {
  const fetchOperation = options.fetchOperation || (async () => {
    const res = await apiFetch(`${state.serverHost}/api/v2/system/server-upgrades/${encodeURIComponent(operationId)}`);
    if (!res.ok) throw new Error(`HTTP ${res.status}`);
    return res.json();
  });
  const sleep = options.sleep || (ms => new Promise(resolve => setTimeout(resolve, ms)));
  const timeoutMs = options.timeoutMs || 90000;
  const startedAt = Date.now();
  let lastError;
  while (Date.now() - startedAt < timeoutMs) {
    try {
      const operation = await fetchOperation();
      if (['succeeded', 'failed', 'rolled_back'].includes(operation.status)) return operation;
    } catch (err) {
      lastError = err;
    }
    await sleep(1000);
  }
  throw lastError || new Error('服务端升级状态查询超时');
}

export function initVersionStatusEvents() {
  const refreshBtn = document.getElementById('versionRefreshBtn');
  if (refreshBtn) refreshBtn.addEventListener('click', () => loadVersionStatus(true));
  const upgradeBtn = document.getElementById('serverUpgradeBtn');
  if (upgradeBtn) {
    upgradeBtn.addEventListener('click', async () => {
      const confirmed = await openConfirmModal({
        title: '确认升级服务端',
        message: '确认下载并替换 HomeAgent Server 二进制并重启服务？',
        detail: '重启期间 Web 控制台会短暂断开连接，系统将自动轮询并验证新版本启动状态。',
        confirmText: '开始升级服务端',
        tone: 'warning',
        triggerEl: upgradeBtn
      });
      if (!confirmed) return;
      upgradeBtn.disabled = true;
      const versionStateEl = document.getElementById('serverVersionState');
      if (versionStateEl) versionStateEl.textContent = '升级中，等待服务重启验证...';
      try {
        const res = await apiFetch(`${state.serverHost}/api/v2/system/server-upgrades`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: '{}' });
        if (!res.ok) throw new Error(await res.text() || `HTTP ${res.status}`);
        const started = await res.json();
        showToast('服务端升级已启动，正在等待重启验证', 'info');
        const result = await monitorServerUpgradeOperation(started.operation_id);
        if (result.status !== 'succeeded') throw new Error(result.error_message || result.status);
        showToast(`服务端已升级至 ${result.target_version}`, 'success');
        await loadVersionStatus(true);
      } catch (err) {
        showToast(`服务端升级失败：${err.message}`, 'error');
        upgradeBtn.disabled = false;
      }
    });
  }
}
