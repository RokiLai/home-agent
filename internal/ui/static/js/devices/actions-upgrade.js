import { state } from '../state.js';
import { apiFetch } from '../api.js';
import { showToast, addLog } from '../utils.js';
import { renderDevices } from './render.js';
import { fetchDevices } from './actions.js';
import { commandHeaders } from './actions-shared.js';
import { openConfirmModal } from '../confirm-modal.js';

const terminalFailureStatuses = new Set(['failed', 'timed_out', 'canceled', 'interrupted']);

export function summarizeUpgradeAllResponse(data) {
  const results = Array.isArray(data.device_results) ? data.device_results : [];
  const dispatched = Number(data.dispatched_count ?? results.filter(r => r.status === 'dispatched').length);
  const skipped = Number(data.skipped_count ?? results.filter(r => r.status === 'skipped').length);
  const failed = Number(data.failed_count ?? results.filter(r => r.status === 'failed').length);
  return { dispatched, skipped, failed, results };
}

async function fetchUpgradeJSON(url) {
  const res = await apiFetch(url);
  if (!res.ok) throw new Error(`HTTP ${res.status}`);
  return res.json();
}

export async function monitorUpgradeResults(results, targetVersion, options = {}) {
  const fetchJSON = options.fetchJSON || fetchUpgradeJSON;
  const refreshDevices = options.refreshDevices || fetchDevices;
  const sleep = options.sleep || (ms => new Promise(resolve => setTimeout(resolve, ms)));
  const timeoutMs = options.timeoutMs || 15 * 60 * 1000;
  const deadline = Date.now() + timeoutMs;
  const pending = new Map(results.filter(r => r.status === 'dispatched').map(r => [r.device_id, r]));
  const outcomes = [];

  while (pending.size > 0 && Date.now() < deadline) {
    await refreshDevices();
    for (const [deviceID, result] of pending) {
      let commandStatus = '';
      let commandError = '';
      if (result.command_id) {
        try {
          const command = await fetchJSON(`${state.serverHost}/api/v1/commands/${encodeURIComponent(result.command_id)}`);
          commandStatus = command.status || '';
          commandError = command.error_message || '';
        } catch (err) {
          commandError = err.message;
        }
      }

      if (terminalFailureStatuses.has(commandStatus)) {
        state.upgradingDevices.delete(deviceID);
        pending.delete(deviceID);
        outcomes.push({ device_id: deviceID, status: commandStatus, error: commandError });
        addLog('warn', `设备 [${deviceID}] 升级${commandStatus}: ${commandError || '未提供错误详情'}`);
        continue;
      }

      const device = state.devices.find(d => d.id === deviceID);
      const expectedVersion = result.target_version || targetVersion;
      if ((commandStatus === 'succeeded' || !result.command_id) && device && device.agent_version === expectedVersion) {
        state.upgradingDevices.delete(deviceID);
        pending.delete(deviceID);
        outcomes.push({ device_id: deviceID, status: 'converged' });
        addLog('success', `设备 [${deviceID}] 已重启并收敛至 ${expectedVersion}`);
      }
    }
    renderDevices();
    if (pending.size > 0) await sleep(2000);
  }

  for (const [deviceID, result] of pending) {
    state.upgradingDevices.delete(deviceID);
    outcomes.push({ device_id: deviceID, status: 'not_converged' });
    addLog('warn', `设备 [${deviceID}] 升级未在规定时间内收敛至 ${result.target_version || targetVersion}`);
  }
  renderDevices();
  return outcomes;
}


export async function handleUpgradeAll() {
  const btnUpgradeAll = document.getElementById('btnUpgradeAll');
  const upgradeAllIcon = document.getElementById('upgradeAllIcon');
  const upgradeAllBtnText = document.getElementById('upgradeAllBtnText');

  if (btnUpgradeAll) btnUpgradeAll.disabled = true;
  if (upgradeAllIcon) upgradeAllIcon.classList.add('spinning');
  if (upgradeAllBtnText) upgradeAllBtnText.innerText = '下发中...';
  addLog('info', '正在读取 Agent 发布通道并准备批量升级...');

  try {
    const versionRes = await apiFetch(`${state.serverHost}/api/v2/system/version-status`);
    if (!versionRes.ok) throw new Error(`版本检查 HTTP ${versionRes.status}`);
    const versionStatus = await versionRes.json();
    const agent = versionStatus.agent || {};
    if (agent.status !== 'available' || !agent.snapshot_id || !agent.latest_version) {
      throw new Error(agent.error_message || 'Agent Release 暂不可用');
    }
    const deviceIDs = state.devices.map(device => device.id);
    const confirmed = await openConfirmModal({
      title: '确认执行全网客户端升级',
      message: `即将向 ${deviceIDs.length} 台设备下发 Agent ${agent.latest_version} 批量自升级任务。`,
      detail: `当前离线 ${agent.device_summary?.offline || 0} 台（离线及不可升级设备将自动跳过）；升级会短暂重启在线 Agent。`,
      confirmText: '确认批量升级',
      tone: 'warning',
      triggerEl: btnUpgradeAll
    });
    if (!confirmed) return;

    const res = await apiFetch(`${state.serverHost}/api/v2/devices/upgrade-batch`, {
      method: 'POST',
	  headers: commandHeaders(),
      body: JSON.stringify({ snapshot_id: agent.snapshot_id, device_ids: deviceIDs })
    });

    const data = await res.json().catch(() => ({}));
    if (!res.ok) {
      if (!(res.status === 409 && Array.isArray(data.device_results) && !data.error)) {
        throw new Error(data.message || data.error || `HTTP ${res.status}`);
      }
    }

    const summary = summarizeUpgradeAllResponse(data);
    showToast(`升级分发：成功 ${summary.dispatched}，跳过 ${summary.skipped}，失败 ${summary.failed}`, summary.failed > 0 ? 'warn' : 'success');
    addLog(summary.failed > 0 ? 'warn' : 'success', `全网升级分发完成：成功 ${summary.dispatched}，跳过 ${summary.skipped}，失败 ${summary.failed}`);
    summary.results.filter(result => result.status !== 'dispatched').forEach(result => {
      addLog(result.status === 'failed' ? 'warn' : 'info', `设备 [${result.device_id}] ${result.status}: ${result.reason || result.message || '-'}`);
    });

    summary.results.filter(result => result.status === 'dispatched').forEach(result => state.upgradingDevices.add(result.device_id));
    renderDevices();
    void monitorUpgradeResults(summary.results, data.target_version || agent.latest_version);
  } catch (err) {
    console.error('Failed to trigger upgrade all:', err);
    showToast(`全网升级失败: ${err.message}`, 'error');
    addLog('warn', `全网升级失败: ${err.message}`);
  } finally {
    if (btnUpgradeAll) btnUpgradeAll.disabled = false;
    if (upgradeAllIcon) upgradeAllIcon.classList.remove('spinning');
    if (upgradeAllBtnText) upgradeAllBtnText.innerText = '全网升级';
  }
}


export async function upgradeDevice(button) {
  const devID = button.dataset.id;
  const hostname = button.dataset.hostname || devID;

  button.disabled = true;
  state.upgradingDevices.add(devID);
  addLog('info', `向设备 [${hostname}] 发送通道内自升级指令...`);

  try {
    const res = await apiFetch(`${state.serverHost}/api/v1/devices/${encodeURIComponent(devID)}/upgrade`, {
      method: 'POST',
	  headers: commandHeaders()
    });

    if (!res.ok) {
      const errText = await res.text();
      throw new Error(errText || `HTTP ${res.status}`);
    }

    showToast(`已向 ${hostname} 下发自升级指令`, 'success');
    addLog('success', `升级指令已成功推送到设备 [${hostname}]`);
  } catch (err) {
    console.error('Failed to upgrade device:', err);
    showToast(`升级指令下发失败: ${err.message}`, 'error');
    addLog('warn', `升级设备 [${hostname}] 失败: ${err.message}`);
  } finally {
    setTimeout(() => {
      state.upgradingDevices.delete(devID);
      renderDevices();
    }, 5000);
  }
}

