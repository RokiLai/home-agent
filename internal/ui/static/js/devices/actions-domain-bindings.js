import { state } from '../state.js';
import { apiFetch } from '../api.js';
import { showToast, escapeHTML } from '../utils.js';
import { openConfirmModal } from '../confirm-modal.js';
import { formatDomainBindingState } from './status-labels.js';

let deviceDomainBindingsSeq = 0;

export async function loadDeviceDomainBindings(deviceId) {
  const panel = document.getElementById('deviceDomainBindings');
  if (!panel) return;
  const reqSeq = ++deviceDomainBindingsSeq;
  try {
    const response = await apiFetch(`${state.serverHost}/api/v1/devices/${encodeURIComponent(deviceId)}/domain-bindings`);
    const data = await response.json();
    if (reqSeq !== deviceDomainBindingsSeq || panel.dataset?.deviceId !== deviceId) return;
    if (!response.ok) throw new Error(data.error || `HTTP ${response.status}`);
    panel.dataset.revision = String(data.revision || 0);
    const list = document.getElementById('deviceDomainBindingList');
    if (list) list.innerHTML = renderDeviceDomainBindingRows(deviceId, data.bindings || []);
  } catch (error) {
	if (reqSeq !== deviceDomainBindingsSeq || panel.dataset?.deviceId !== deviceId) return;
	const list = document.getElementById('deviceDomainBindingList');
	if (list) list.textContent = `域名状态暂不可用：${error.message}`;
  }
}

export function toggleDeviceDomainBindingType() {
  const typeEl = document.getElementById('deviceDomainBindingType');
  const cnameFields = document.getElementById('deviceDomainBindingCnameFields');
  const input = document.getElementById('deviceDomainBindingInput');
  const isCname = (typeEl?.value || 'AAAA').toUpperCase() === 'CNAME';
  if (cnameFields) cnameFields.style.display = isCname ? 'flex' : 'none';
  if (input) input.placeholder = isCname ? '例如 app.rokilai.online' : '例如 mbp.rokilai.online';
}

export function renderDeviceDomainBindingRows(deviceId, bindings) {
  if (!bindings.length) return '<div class="text-muted font-sm">暂无受管域名</div>';
  return bindings.map(binding => {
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
    const enableLabel = binding.config_state === 'observing' ? '确认接管' : '重新启用';
    const primaryAction = binding.config_state === 'disabled' || binding.config_state === 'observing'
      ? `<button class="btn btn-primary" data-device-id="${escapeHTML(deviceId)}" data-binding-id="${escapeHTML(binding.binding_id)}" data-revision="${escapeHTML(String(binding.revision))}" onclick="enableDeviceDomainBinding(this.dataset.deviceId, this.dataset.bindingId, Number(this.dataset.revision))">${enableLabel}</button>`
      : `<button class="btn btn-secondary" data-device-id="${escapeHTML(deviceId)}" data-binding-id="${escapeHTML(binding.binding_id)}" data-revision="${escapeHTML(String(binding.revision))}" onclick="disableDeviceDomainBinding(this.dataset.deviceId, this.dataset.bindingId, Number(this.dataset.revision))">禁用</button>`;
    const stateMeta = formatDomainBindingState(binding.config_state, binding.runtime_state);
    return `<div class="detail-row"><div><div class="domain-binding-title"><strong>${escapeHTML(binding.fqdn)}</strong>${typeBadge}${proxyBadge}</div>${targetLine}<div class="text-muted font-sm" title="${escapeHTML(stateMeta.raw)}">${escapeHTML(stateMeta.text)}</div>${errorLine}</div><div class="detail-actions">${primaryAction}<button class="btn btn-danger" data-device-id="${escapeHTML(deviceId)}" data-binding-id="${escapeHTML(binding.binding_id)}" data-revision="${escapeHTML(String(binding.revision))}" onclick="deleteDeviceDomainBinding(this.dataset.deviceId, this.dataset.bindingId, Number(this.dataset.revision))">删除</button></div></div>`;
  }).join('');
}

let deviceDomainBindingSubmitting = false;

export async function createDeviceDomainBinding(deviceId) {
  if (deviceDomainBindingSubmitting) return;
  const input = document.getElementById('deviceDomainBindingInput');
  const panel = document.getElementById('deviceDomainBindings');
  const typeEl = document.getElementById('deviceDomainBindingType');
  const targetInput = document.getElementById('deviceDomainBindingTargetInput');
  const proxiedInput = document.getElementById('deviceDomainBindingProxied');
  const fqdn = input?.value.trim(); if (!fqdn) return;
  const recordType = (typeEl?.value || 'AAAA').toUpperCase();
  const targetFqdn = recordType === 'CNAME' ? (targetInput?.value.trim() || '') : '';
  if (recordType === 'CNAME' && !targetFqdn) {
    showToast('请输入 CNAME 目标域名', 'error');
    return;
  }
  const proxied = recordType === 'CNAME' ? Boolean(proxiedInput?.checked) : false;

  deviceDomainBindingSubmitting = true;
  try {
    const preflightBody = recordType === 'CNAME'
      ? { fqdn, record_type: 'CNAME', target_fqdn: targetFqdn }
      : { fqdn };
    const preflightResponse = await apiFetch(`${state.serverHost}/api/v1/devices/${encodeURIComponent(deviceId)}/domain-bindings/preflight`, {method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify(preflightBody)});
    const preflight = await preflightResponse.json();
    if (!preflightResponse.ok || !preflight.available) {
      showToast(preflight?.error === 'invalid_cname' ? 'CNAME 配置无效（禁止根域名、自指或环路）' : '域名预检失败或已被占用', 'error');
      await loadDeviceDomainBindings(deviceId);
      return;
    }
    const existingPrompt = preflight.requires_type_replacement
      ? `预检通过：${preflight.fqdn}\n检测到 Cloudflare 当前存在 ${preflight.record?.record_type || 'AAAA'} 记录（${preflight.record?.content || preflight.record?.ipv6 || ''}），启用后将删除旧记录并创建 CNAME -> ${preflight.target_fqdn || targetFqdn}。是否标记为接管已有记录？`
      : `预检通过：${preflight.fqdn}\n该域名是否已有需要迁移的 DNS 记录？`;
    const existingRecord = await openConfirmModal({
      title: '域名预检结果',
      message: existingPrompt,
      confirmText: '已有旧记录，标记接管',
      cancelText: '无旧记录，直接新建',
      tone: 'primary'
    });
    const confirmedSave = await openConfirmModal({
      title: '保存设备域名绑定',
      message: `确认保存 ${preflight.fqdn}？保存不会立即写入 DNS。`,
      confirmText: '确认保存',
      tone: 'primary'
    });
    if (!confirmedSave) return;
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
    const response = await apiFetch(`${state.serverHost}/api/v1/devices/${encodeURIComponent(deviceId)}/domain-bindings`, {method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify(createBody)});
    if (!response.ok) {
      let message = '保存设备域名失败';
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
      await loadDeviceDomainBindings(deviceId);
      return;
    }
    input.value = '';
    await loadDeviceDomainBindings(deviceId);
  } catch (error) {
    showToast(error.message || '网络异常，保存设备域名失败', 'error');
    await loadDeviceDomainBindings(deviceId);
  } finally {
    deviceDomainBindingSubmitting = false;
  }
}

export async function enableDeviceDomainBinding(deviceId, bindingId, revision) {
  const confirmed = await openConfirmModal({
    title: '接管并启用域名',
    message: '确认 ddns-go 或其他发布者已停止管理该域名，并由 HomeAgent 接管？',
    confirmText: '确认接管',
    tone: 'warning'
  });
  if (!confirmed) return;
  const response = await apiFetch(`${state.serverHost}/api/v1/devices/${encodeURIComponent(deviceId)}/domain-bindings/${encodeURIComponent(bindingId)}/enable`, {method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({expected_revision:revision, publisher_disabled_confirmed:true})});
  if (!response.ok) { showToast(await domainBindingError(response, '启用域名失败'), 'error'); return; }
  await loadDeviceDomainBindings(deviceId);
}

export async function disableDeviceDomainBinding(deviceId, bindingId, revision) {
  const confirmed = await openConfirmModal({
    title: '禁用域名调和',
    message: '禁用后 HomeAgent 将停止调和，但 DNS AAAA 不会自动删除。确认继续？',
    confirmText: '确认禁用',
    tone: 'warning'
  });
  if (!confirmed) return;
  const response = await apiFetch(`${state.serverHost}/api/v1/devices/${encodeURIComponent(deviceId)}/domain-bindings/${encodeURIComponent(bindingId)}/disable`, {method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({expected_revision:revision})});
  if (!response.ok) { showToast(await domainBindingError(response, '禁用域名失败'), 'error'); return; }
  await loadDeviceDomainBindings(deviceId);
}

export async function deleteDeviceDomainBinding(deviceId, bindingId, revision) {
  const confirmed = await openConfirmModal({
    title: '删除域名绑定',
    message: '删除绑定不会删除 Cloudflare DNS AAAA 记录，并将释放该域名供重新绑定。确认继续？',
    confirmText: '确认删除',
    tone: 'danger'
  });
  if (!confirmed) return;
  const response = await apiFetch(`${state.serverHost}/api/v1/devices/${encodeURIComponent(deviceId)}/domain-bindings/${encodeURIComponent(bindingId)}`, {method:'DELETE', headers:{'Content-Type':'application/json'}, body:JSON.stringify({expected_revision:revision})});
  if (!response.ok) { showToast(await domainBindingError(response, '删除域名绑定失败'), 'error'); return; }
  await loadDeviceDomainBindings(deviceId);
}

async function domainBindingError(response, fallback) {
  try {
    const data = await response.json();
    return data.error || fallback;
  } catch (_) {
    return fallback;
  }
}

if (typeof window !== 'undefined') {
  window.loadDeviceDomainBindings = loadDeviceDomainBindings;
  window.toggleDeviceDomainBindingType = toggleDeviceDomainBindingType;
  window.createDeviceDomainBinding = createDeviceDomainBinding;
  window.enableDeviceDomainBinding = enableDeviceDomainBinding;
  window.disableDeviceDomainBinding = disableDeviceDomainBinding;
  window.deleteDeviceDomainBinding = deleteDeviceDomainBinding;
}
