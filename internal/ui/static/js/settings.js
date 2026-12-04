import { state, sanitizeHost } from './state.js';
import { showToast, addLog, escapeHTML } from './utils.js';
import { updateInstallCommand } from './onboarding.js';
import { apiFetch } from './api.js';
import { fetchUsersList } from './users.js';
import { fetchGitHubStatus } from './github.js';
import { loadFileSettings } from './files.js';

export function switchSettingsSection(sectionName) {
  const validSections = ['general', 'version', 'network', 'files', 'users', 'github', 'about'];
  const isAll = !sectionName || sectionName === 'all';
  let section = isAll ? 'all' : (validSections.includes(sectionName) ? sectionName : 'general');

  // RBAC fallback protection: non-owner cannot switch to users section
  if (section === 'users' && state.currentUser && state.currentUser.role !== 'owner') {
    section = 'general';
  }
  state.currentSettingsSection = section;

  // Toggle section visibility
  const sections = document.querySelectorAll('.settings-section');
  sections.forEach(sec => {
    const secSection = (sec.dataset && sec.dataset.section) || (sec.id ? sec.id.replace('settingsSec', '').toLowerCase() : '');
    if (section === 'all') {
      if (secSection === 'users' && state.currentUser && state.currentUser.role !== 'owner') {
        sec.classList.remove('active');
      } else {
        sec.classList.add('active');
      }
    } else {
      if (secSection === section) {
        sec.classList.add('active');
      } else {
        sec.classList.remove('active');
      }
    }
  });

  // Toggle tabs
  const tabs = document.querySelectorAll('.settings-tab');
  tabs.forEach(tab => {
    const tabSection = (tab.dataset && tab.dataset.section) || '';
    if (section === 'all') {
      if (tabSection === 'all') {
        tab.classList.add('active');
      } else {
        tab.classList.remove('active');
      }
    } else {
      if (tabSection === section) {
        tab.classList.add('active');
      } else {
        tab.classList.remove('active');
      }
    }
  });

  // On demand data loading
  if (section === 'version' || section === 'about' || section === 'all') {
    loadVersionStatus();
  }
  if (section === 'general' || section === 'network' || section === 'all') {
    loadServerDomainBindings();
  }
  if (section === 'network' || section === 'all') {
    loadServerNetworkSettings();
  }
  if (section === 'files' || section === 'all') {
    loadFileSettings().catch(() => {});
  }
  if ((section === 'users' || section === 'all') && state.currentUser && state.currentUser.role === 'owner') {
    fetchUsersList();
  }
  if ((section === 'github' || section === 'all') && (!state.currentUser || !state.currentUser.role || state.currentUser.role === 'owner')) {
    fetchGitHubStatus();
  }
}

export function initSettingsForm() {
  const settingsServerUrlInput = document.getElementById('settingsServerUrlInput');
  if (settingsServerUrlInput) {
    settingsServerUrlInput.value = localStorage.getItem('homeagent_server_url') || '';
  }

  initServerNetworkEvents();
  initVersionStatusEvents();
}

export function refreshSettingsData() {
  loadServerNetworkSettings();
  loadServerDomainBindings();
  loadVersionStatus();
}

function renderDomainBindingRows(bindings) {
  const visible = bindings.filter(binding => binding.config_state !== 'deleted');
  if (!visible.length) return '<div class="text-muted font-sm">暂无受管域名</div>';
  return visible.map(binding => {
    const recordType = (binding.record_type || 'AAAA').toUpperCase();
    const typeBadge = `<span class="domain-binding-badge domain-binding-badge-${recordType.toLowerCase()}">${escapeHTML(recordType)}</span>`;
    const proxyBadge = binding.proxied ? '<span class="domain-binding-badge domain-binding-badge-proxied">代理</span>' : '';
    const targetValue = recordType === 'CNAME'
      ? (binding.target_fqdn || binding.provider_target || '')
      : (binding.provider_ipv6 || binding.desired_ipv6 || '');
    const targetLine = targetValue
      ? `<div class="text-muted font-sm">${recordType === 'CNAME' ? '→ ' : ''}${escapeHTML(targetValue)}</div>`
      : '';
    const errorLine = binding.last_error
      ? `<div class="text-danger font-sm">${escapeHTML(binding.last_error)}</div>`
      : '';
    const primaryAction = binding.config_state === 'observing' || binding.config_state === 'disabled'
      ? `<button type="button" class="btn btn-primary" data-binding-id="${escapeHTML(binding.binding_id)}" data-revision="${escapeHTML(String(binding.revision))}" onclick="enableServerDomainBinding(this.dataset.bindingId, Number(this.dataset.revision))">${binding.config_state === 'observing' ? '确认接管' : '重新启用'}</button>`
      : binding.config_state === 'enabled'
        ? `<button type="button" class="btn btn-secondary" data-binding-id="${escapeHTML(binding.binding_id)}" data-revision="${escapeHTML(String(binding.revision))}" onclick="disableServerDomainBinding(this.dataset.bindingId, Number(this.dataset.revision))">禁用</button>`
        : '';
    return `<div class="detail-row"><div><div class="domain-binding-title"><strong>${escapeHTML(binding.fqdn)}</strong>${typeBadge}${proxyBadge}</div>${targetLine}<div class="text-muted font-sm">${escapeHTML(binding.config_state)} / ${escapeHTML(binding.runtime_state)}</div>${errorLine}</div><div class="detail-actions">${primaryAction}<button type="button" class="btn btn-danger" data-binding-id="${escapeHTML(binding.binding_id)}" data-revision="${escapeHTML(String(binding.revision))}" onclick="deleteServerDomainBinding(this.dataset.bindingId, Number(this.dataset.revision))">删除</button></div></div>`;
  }).join('');
}

export function toggleServerDomainBindingType() {
  const typeEl = document.getElementById('serverDomainBindingType');
  const cnameFields = document.getElementById('serverDomainBindingCnameFields');
  const input = document.getElementById('serverDomainBindingInput');
  const isCname = (typeEl?.value || 'AAAA').toUpperCase() === 'CNAME';
  if (cnameFields) cnameFields.style.display = isCname ? 'flex' : 'none';
  if (input) input.placeholder = isCname ? '例如 vibeone.rokilai.online' : '例如 home.rokilai.online';
}

export async function loadServerDomainBindings() {
  const panel = document.getElementById('serverDomainBindings');
  if (!panel) return;
  try {
    const response = await apiFetch(`${state.serverHost}/api/v1/server/domain-bindings`);
    const data = await response.json();
    if (!response.ok) throw new Error(data.error || `HTTP ${response.status}`);
    panel.dataset.revision = String(data.revision || 0);
    const provider = document.getElementById('serverDomainBindingProvider');
    if (provider) provider.textContent = data.provider?.diagnostic || '配置状态未知';
    const list = document.getElementById('serverDomainBindingList');
    if (list) list.innerHTML = renderDomainBindingRows(data.bindings || []);
  } catch (error) {
	const provider = document.getElementById('serverDomainBindingProvider');
	if (provider) provider.textContent = `域名状态暂不可用：${error.message}`;
  }
}

let serverDomainBindingSubmitting = false;

export async function createServerDomainBinding() {
  if (serverDomainBindingSubmitting) return;
  const input = document.getElementById('serverDomainBindingInput');
  const panel = document.getElementById('serverDomainBindings');
  const typeEl = document.getElementById('serverDomainBindingType');
  const targetInput = document.getElementById('serverDomainBindingTargetInput');
  const proxiedInput = document.getElementById('serverDomainBindingProxied');
  const fqdn = input?.value.trim();
  if (!fqdn) return;
  const recordType = (typeEl?.value || 'AAAA').toUpperCase();
  const targetFqdn = recordType === 'CNAME' ? (targetInput?.value.trim() || '') : '';
  if (recordType === 'CNAME' && !targetFqdn) {
    showToast('请输入 CNAME 目标域名', 'error');
    return;
  }
  const proxied = recordType === 'CNAME' ? Boolean(proxiedInput?.checked) : false;

  serverDomainBindingSubmitting = true;
  try {
    const preflightBody = recordType === 'CNAME'
      ? { fqdn, record_type: 'CNAME', target_fqdn: targetFqdn }
      : { fqdn };
    const preflightResponse = await apiFetch(`${state.serverHost}/api/v1/server/domain-bindings/preflight`, { method: 'POST', headers: {'Content-Type':'application/json'}, body: JSON.stringify(preflightBody) });
    const preflight = await preflightResponse.json();
    if (!preflightResponse.ok || !preflight.available) {
      showToast(preflight?.error === 'invalid_cname' ? 'CNAME 配置无效（禁止根域名、自指或环路）' : '域名预检失败或已被占用', 'error');
      await loadServerDomainBindings();
      return;
    }
    const existingPrompt = preflight.requires_type_replacement
      ? `预检通过：${preflight.fqdn}\n检测到 Cloudflare 当前存在 ${preflight.record?.record_type || 'AAAA'} 记录（${preflight.record?.content || preflight.record?.ipv6 || ''}），启用后将删除旧记录并创建 CNAME -> ${preflight.target_fqdn || targetFqdn}。是否标记为接管已有记录？`
      : `预检通过：${preflight.fqdn}\n该域名是否已有需要迁移的 DNS 记录？`;
    const existingRecord = confirm(existingPrompt);
    if (!confirm(`确认保存 ${preflight.fqdn}？保存不会立即写入 DNS。`)) return;
    const createBody = {
      fqdn: preflight.fqdn,
      expected_revision: Number(panel?.dataset.revision || 0),
      existing_record: existingRecord
    };
    if (recordType === 'CNAME') {
      createBody.record_type = 'CNAME';
      createBody.target_fqdn = preflight.target_fqdn || targetFqdn;
      createBody.proxied = proxied;
    }
    const response = await apiFetch(`${state.serverHost}/api/v1/server/domain-bindings`, { method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify(createBody) });
    if (!response.ok) {
      let message = '保存域名失败';
      try {
        const errData = await response.json();
        if (errData.code === 'fqdn_already_exists') {
          message = '域名已被占用或已存在，请检查列表';
        } else if (errData.error === 'invalid_cname') {
          message = 'CNAME 配置无效（禁止根域名、自指或环路）';
        } else if (errData.error) {
          message = errData.error;
        }
      } catch (_) {}
      showToast(message, 'error');
      await loadServerDomainBindings();
      return;
    }
    input.value = '';
    await loadServerDomainBindings();
  } catch (error) {
    showToast(error.message || '网络异常，保存域名失败', 'error');
    await loadServerDomainBindings();
  } finally {
    serverDomainBindingSubmitting = false;
  }
}

export async function disableServerDomainBinding(bindingId, revision) {
  if (!confirm('禁用后 HomeAgent 将停止调和，但 DNS 记录不会自动删除。确认继续？')) return;
  await transitionServerDomainBinding(bindingId, 'disable', 'POST', { expected_revision: revision }, '禁用域名失败');
}

export async function enableServerDomainBinding(bindingId, revision) {
  if (!confirm('确认其他发布者已停止管理该域名，并由 HomeAgent 创建或更新 DNS 记录？')) return;
  await transitionServerDomainBinding(bindingId, 'enable', 'POST', { expected_revision: revision, publisher_disabled_confirmed: true }, '启用域名失败');
}

export async function deleteServerDomainBinding(bindingId, revision) {
  if (!confirm('删除绑定不会删除 Cloudflare DNS AAAA/CNAME 记录，并将释放该域名供重新绑定。确认继续？')) return;
  await transitionServerDomainBinding(bindingId, '', 'DELETE', { expected_revision: revision }, '删除域名绑定失败');
}

async function transitionServerDomainBinding(bindingId, action, method, body, fallback) {
  const url = `${state.serverHost}/api/v1/server/domain-bindings/${encodeURIComponent(bindingId)}${action ? `/${action}` : ''}`;
  try {
    const response = await apiFetch(url, { method, headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) });
    if (!response.ok) {
      let message = fallback;
      try {
        message = (await response.json()).error || fallback;
      } catch (_) {}
      showToast(message);
      if (response.status === 404 || response.status === 409) await loadServerDomainBindings();
      return;
    }
    await loadServerDomainBindings();
  } catch (error) {
    showToast(error.message === 'Unauthorized' ? '登录状态已失效' : `${fallback}：${error.message}`);
  }
}

if (typeof window !== 'undefined') {
  window.toggleServerDomainBindingType = toggleServerDomainBindingType;
  window.createServerDomainBinding = createServerDomainBinding;
  window.enableServerDomainBinding = enableServerDomainBinding;
  window.disableServerDomainBinding = disableServerDomainBinding;
  window.deleteServerDomainBinding = deleteServerDomainBinding;
}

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
  if (upgradeBtn) {
    upgradeBtn.disabled = isNonOwner || server.update_state !== 'update_available' || server.status !== 'available' || server.upgrade_supported !== true;
    upgradeBtn.title = isNonOwner
      ? '仅所有者 (Owner) 可执行服务端自升级'
      : (server.upgrade_supported === true ? '' : '尚未安装独立恢复监督器，服务端自升级保持禁用');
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
      showToast(String(err.message || '').includes('429') ? '版本检查过于频繁，请稍后再试' : `检查更新失败：${err.message}`);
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

function initVersionStatusEvents() {
  const refreshBtn = document.getElementById('versionRefreshBtn');
  if (refreshBtn) refreshBtn.addEventListener('click', () => loadVersionStatus(true));
  const upgradeBtn = document.getElementById('serverUpgradeBtn');
  if (upgradeBtn) {
    upgradeBtn.addEventListener('click', async () => {
      if (!window.confirm('确认下载并替换 Server 二进制？服务将重启。')) return;
      if (!window.confirm('再次确认：重启期间控制台会暂时断开。')) return;
      upgradeBtn.disabled = true;
      try {
        const res = await apiFetch(`${state.serverHost}/api/v2/system/server-upgrades`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: '{}' });
        if (!res.ok) throw new Error(await res.text() || `HTTP ${res.status}`);
        const started = await res.json();
        showToast('服务端升级已启动，正在等待重启验证');
        const result = await monitorServerUpgradeOperation(started.operation_id);
        if (result.status !== 'succeeded') throw new Error(result.error_message || result.status);
        showToast(`服务端已升级至 ${result.target_version}`);
        await loadVersionStatus(true);
      } catch (err) {
        showToast(`服务端升级失败：${err.message}`, 'error');
        upgradeBtn.disabled = false;
      }
    });
  }
}

function updateServerIPv6EndpointURL() {
  const input = document.getElementById('serverIPv6EndpointInput');
  if (!input) return;
  let base = state.serverHost || (typeof window !== 'undefined' && window.location ? window.location.origin : '');
  if (!base) base = 'http://127.0.0.1:8080';
  input.value = `${base.replace(/\/+$/, '')}/api/v1/server/ipv6`;
}

function initServerNetworkEvents() {
  const switchEl = document.getElementById('serverNetworkEnabledSwitch');
  const saveBtn = document.getElementById('serverNetworkSaveBtn');
  const redetectBtn = document.getElementById('serverNetworkRedetectBtn');
  const copyBtn = document.getElementById('copyServerIPv6EndpointBtn');
  const endpointInput = document.getElementById('serverIPv6EndpointInput');

  if (switchEl) {
    switchEl.addEventListener('change', () => {
      updateServerNetworkFieldState(switchEl.checked);
    });
  }

  if (saveBtn) {
    saveBtn.addEventListener('click', () => {
      saveServerNetworkSettings();
    });
  }
  if (redetectBtn) {
    redetectBtn.addEventListener('click', async () => {
      redetectBtn.disabled = true;
      redetectBtn.textContent = '探测中...';
      try {
        await detectServerNetwork(true);
      } finally {
        redetectBtn.disabled = false;
        redetectBtn.textContent = '重新探测';
      }
    });
  }

  if (copyBtn) {
    copyBtn.addEventListener('click', async () => {
      updateServerIPv6EndpointURL();
      const url = endpointInput ? endpointInput.value : '';
      if (!url) return;
      try {
        if (navigator.clipboard && navigator.clipboard.writeText) {
          await navigator.clipboard.writeText(url);
        } else if (endpointInput) {
          endpointInput.select();
          document.execCommand('copy');
        }
        showToast('已复制接口地址', 'success');
      } catch (err) {
        showToast('复制失败，请手动复制', 'error');
      }
    });
  }

  updateServerIPv6EndpointURL();
}

let serverNetworkDetectionId = '';
let serverNetworkConfigVersion = 0;

function updateServerNetworkFieldState(enabled) {
  const fields = document.getElementById('serverNetworkFields');
  const recordsInput = document.getElementById('serverNetworkRecordsInput');
  const writerConfirmed = document.getElementById('serverNetworkExternalWriterConfirmed');

  if (fields) {
    fields.style.opacity = enabled ? '1' : '0.5';
  }
  if (recordsInput) {
    recordsInput.disabled = !enabled;
  }
  if (writerConfirmed) {
    writerConfirmed.disabled = !enabled;
  }
}

function renderServerNetworkStatus(data) {
  const switchEl = document.getElementById('serverNetworkEnabledSwitch');
  const recordsInput = document.getElementById('serverNetworkRecordsInput');
  const badgeEl = document.getElementById('serverNetworkStatusBadge');
  const currentIpEl = document.getElementById('serverNetworkCurrentIp');
  const lastSyncEl = document.getElementById('serverNetworkLastSyncTime');

  if (switchEl) {
    switchEl.checked = !!data.enabled;
    updateServerNetworkFieldState(!!data.enabled);
  }
  serverNetworkConfigVersion = Number(data.config_version || serverNetworkConfigVersion || 1);
  if (recordsInput) {
    recordsInput.value = (data.records || []).join(', ');
  }
  if (currentIpEl) {
    currentIpEl.textContent = data.resolved_address || data.current_address || data.current_ip || '未探测';
  }
  if (lastSyncEl) {
    lastSyncEl.textContent = data.last_sync ? new Date(data.last_sync).toLocaleString() : '-';
  }

  if (badgeEl) {
    badgeEl.className = 'badge';
    if (data.status === 'standalone_detector' || data.status === 'synced') {
      badgeEl.classList.add('badge-success');
      badgeEl.textContent = '探测正常';
      badgeEl.title = '服务端 IPv6 探测正常';
    } else if (data.status === 'no_address') {
      badgeEl.classList.add('badge-warning');
      badgeEl.textContent = '无有效 IPv6';
      badgeEl.title = '当前物理网卡未分配有效公网 IPv6';
    } else if (data.status === 'error') {
      badgeEl.classList.add('badge-danger');
      badgeEl.textContent = '探测失败';
      badgeEl.title = data.last_error || '网络探测异常';
    } else {
      badgeEl.classList.add('badge-secondary');
      badgeEl.textContent = '就绪';
      badgeEl.title = '';
    }
  }
}

async function detectServerNetwork(interactive = false) {
  const ifaceEl = document.getElementById('serverNetworkResolvedInterface');
  const addressEl = document.getElementById('serverNetworkResolvedAddress');
  const messageEl = document.getElementById('serverNetworkDetectionMessage');
  const badgeEl = document.getElementById('serverNetworkStatusBadge');

  if (ifaceEl) ifaceEl.textContent = '探测中';
  if (addressEl) addressEl.textContent = '探测中';
  if (badgeEl) {
    badgeEl.className = 'badge badge-info';
    badgeEl.textContent = '探测中';
  }

  try {
    const res = await apiFetch(`${state.serverHost}/api/v1/server/network/candidates`);
    const data = await res.json();
    if (!res.ok || data.status !== 'ready') {
      serverNetworkDetectionId = '';
      if (ifaceEl) ifaceEl.textContent = data.resolved_interface || '-';
      if (addressEl) addressEl.textContent = '未解析';
      const errMsg = (data.errors || ['自动解析失败']).join('；');
      if (messageEl) messageEl.textContent = errMsg;
      if (badgeEl) {
        badgeEl.className = data.status === 'no_address' ? 'badge badge-warning' : 'badge badge-danger';
        badgeEl.textContent = data.status === 'no_address' ? '无有效 IPv6' : '探测失败';
      }
      if (interactive) {
        showToast(errMsg, 'error');
      }
      return false;
    }

    serverNetworkDetectionId = data.detection_id;
    if (ifaceEl) ifaceEl.textContent = data.resolved_interface || '-';
    if (addressEl) addressEl.textContent = data.resolved_address || '未解析';
    if (messageEl) messageEl.textContent = '已按当前默认 IPv6 路由和稳定地址筛选规则自动确定。';
    if (badgeEl) {
      badgeEl.className = 'badge badge-success';
      badgeEl.textContent = '探测正常';
    }
    if (interactive) {
      showToast('网络探测完成', 'success');
    }
    return true;
  } catch (err) {
    serverNetworkDetectionId = '';
    if (ifaceEl) ifaceEl.textContent = '-';
    if (addressEl) addressEl.textContent = '未解析';
    const errMsg = `探测异常: ${err.message}`;
    if (messageEl) messageEl.textContent = errMsg;
    if (badgeEl) {
      badgeEl.className = 'badge badge-danger';
      badgeEl.textContent = '探测异常';
    }
    if (interactive) {
      showToast(errMsg, 'error');
    }
    return false;
  }
}

export async function loadServerNetworkSettings() {
  updateServerIPv6EndpointURL();
  const badgeEl = document.getElementById('serverNetworkStatusBadge');
  if (!badgeEl && !document.getElementById('serverNetworkResolvedInterface')) return;

  try {
    const res = await apiFetch(`${state.serverHost}/api/v1/server/network`);
    if (res.status === 403) {
      return;
    }
    if (!res.ok) {
      return;
    }
    const data = await res.json();
    renderServerNetworkStatus(data);
    await detectServerNetwork(false);
  } catch (err) {
    // 忽略加载异常
  }
}

export async function saveServerNetworkSettings() {
  const switchEl = document.getElementById('serverNetworkEnabledSwitch');
  const recordsInput = document.getElementById('serverNetworkRecordsInput');
  const writerConfirmed = document.getElementById('serverNetworkExternalWriterConfirmed');
  const saveBtn = document.getElementById('serverNetworkSaveBtn');

  if (!switchEl) return;

  const enabled = switchEl.checked;
  const rawRecords = recordsInput ? recordsInput.value.trim() : '';
  const records = rawRecords ? rawRecords.split(',').map(s => s.trim()).filter(Boolean) : [];

  if (enabled) {
    if (records.length === 0) {
      showToast('请输入至少一个受管域名', 'error');
      if (recordsInput) recordsInput.focus();
      return;
    }
    if (!writerConfirmed || !writerConfirmed.checked) {
      showToast('请确认域名所有权并停止其他 DDNS 发布器', 'error');
      return;
    }
  }

  const payload = { enabled, records, config_version: serverNetworkConfigVersion };

  if (saveBtn) {
    saveBtn.disabled = true;
    saveBtn.textContent = '保存中...';
  }

  try {
    if (enabled) {
      if (!serverNetworkDetectionId && !(await detectServerNetwork())) {
        showToast('当前无法自动解析有效 IPv6 地址', 'error');
        return;
      }
      const validateRes = await apiFetch(`${state.serverHost}/api/v1/server/network/validate`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ detection_id: serverNetworkDetectionId, records }),
      });
      const validation = await validateRes.json();
      if (!validateRes.ok || validation.validation_status !== 'valid') {
        serverNetworkDetectionId = '';
        showToast(validation.error || validation.error_code || '配置预检失败', 'error');
        return;
      }
      payload.validation_token = validation.validation_token;
      payload.external_writer_confirmed = true;
    }
    const res = await apiFetch(`${state.serverHost}/api/v1/server/network`, {
      method: 'PUT',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
    });

    const data = await res.json();
    if (!res.ok) {
      showToast(data.error || '保存自举网络设置失败', 'error');
      return;
    }

    renderServerNetworkStatus(data);
    showToast('自举网络设置已更新', 'success');
    addLog('success', enabled ? '已启用服务端 IPv6 自动解析与 DDNS 自举' : '已停用服务端 IPv6 自举');
  } catch (err) {
    showToast(`保存失败: ${err.message}`, 'error');
  } finally {
    if (saveBtn) {
      saveBtn.disabled = false;
      saveBtn.textContent = '保存自举配置';
    }
  }
}

export function saveSettingsForm(onSettingsChanged) {
  const settingsServerUrlInput = document.getElementById('settingsServerUrlInput');
  const newServer = settingsServerUrlInput ? settingsServerUrlInput.value.trim() : '';

  if (newServer) {
    const cleanServer = sanitizeHost(newServer);
    if (cleanServer) {
      localStorage.setItem('homeagent_server_url', cleanServer);
    } else {
      localStorage.removeItem('homeagent_server_url');
    }
    state.serverHost = cleanServer;
  } else {
    localStorage.removeItem('homeagent_server_url');
    state.serverHost = '';
  }

  updateInstallCommand();
  showToast('服务端地址设置已保存');
  addLog('success', '已更新服务端通信参数配置');
  if (onSettingsChanged) {
    onSettingsChanged();
  }
}

export function clearSettingsToken(onSettingsChanged) {
  const settingsServerUrlInput = document.getElementById('settingsServerUrlInput');
  if (settingsServerUrlInput) settingsServerUrlInput.value = '';
  localStorage.removeItem('homeagent_server_url');
  state.serverHost = '';
  updateInstallCommand();
  showToast('已重置服务端地址设置');
  addLog('info', '已重置服务端通信参数');
  if (onSettingsChanged) {
    onSettingsChanged();
  }
}
