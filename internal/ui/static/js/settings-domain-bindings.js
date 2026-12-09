import { state } from './state.js';
import { showToast, escapeHTML } from './utils.js';
import { apiFetch } from './api.js';
import { openConfirmModal } from './confirm-modal.js';
import { formatDomainBindingState } from './devices/status-labels.js';

function renderDomainBindingRows(bindings) {
  const visible = bindings.filter(binding => binding.config_state !== 'deleted');
  if (!visible.length) return '<div class="text-muted font-sm">暂无受管域名</div>';
  const canMutate = !state.currentUser?.role || state.currentUser.role === 'owner';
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
    const primaryAction = canMutate
      ? (binding.config_state === 'observing' || binding.config_state === 'disabled'
        ? `<button type="button" class="btn btn-primary" data-binding-id="${escapeHTML(binding.binding_id)}" data-revision="${escapeHTML(String(binding.revision))}" onclick="enableServerDomainBinding(this.dataset.bindingId, Number(this.dataset.revision))">${binding.config_state === 'observing' ? '确认接管' : '重新启用'}</button>`
        : binding.config_state === 'enabled'
          ? `<button type="button" class="btn btn-secondary" data-binding-id="${escapeHTML(binding.binding_id)}" data-revision="${escapeHTML(String(binding.revision))}" onclick="disableServerDomainBinding(this.dataset.bindingId, Number(this.dataset.revision))">禁用</button>`
          : '')
      : '';
    const actionsHTML = canMutate
      ? `<div class="detail-actions">${primaryAction}<button type="button" class="btn btn-danger" data-binding-id="${escapeHTML(binding.binding_id)}" data-revision="${escapeHTML(String(binding.revision))}" onclick="deleteServerDomainBinding(this.dataset.bindingId, Number(this.dataset.revision))">删除</button></div>`
      : '';
    const stateMeta = formatDomainBindingState(binding.config_state, binding.runtime_state);
    return `<div class="detail-row"><div><div class="domain-binding-title"><strong>${escapeHTML(binding.fqdn)}</strong>${typeBadge}${proxyBadge}</div>${targetLine}<div class="text-muted font-sm" title="${escapeHTML(stateMeta.raw)}">${escapeHTML(stateMeta.text)}</div>${errorLine}</div>${actionsHTML}</div>`;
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
  const existingRecordInput = document.getElementById('serverDomainBindingExistingRecord');
  const createBtn = document.getElementById('btnCreateServerDomainBinding');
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
    const existingRecord = Boolean(existingRecordInput?.checked)
      || Boolean(preflight.requires_type_replacement)
      || Boolean(preflight.record?.exists);
    const saveDetail = preflight.requires_type_replacement
      ? `检测到 Cloudflare 当前存在 ${preflight.record?.record_type || 'AAAA'} 记录（${preflight.record?.content || preflight.record?.ipv6 || ''}），将保存为接管已有记录（观察模式）；启用时将替换为 CNAME → ${preflight.target_fqdn || targetFqdn}。保存本身不会立即写入 DNS。`
      : (existingRecord
        ? '将以「接管已有 DNS 记录」模式保存（观察模式），保存本身不会立即修改 Cloudflare DNS 记录。'
        : '预检通过；保存后仅写入配置，不会立即修改 Cloudflare DNS 记录。');
    const confirmed = await openConfirmModal({
      title: '确认保存受管域名',
      message: `确认保存受管域名「${preflight.fqdn}」？`,
      detail: saveDetail,
      confirmText: '确认保存',
      tone: 'primary',
      triggerEl: createBtn
    });
    if (!confirmed) return;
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
    if (existingRecordInput) existingRecordInput.checked = false;
    showToast(`受管域名「${preflight.fqdn}」已保存`, 'success');
    await loadServerDomainBindings();
  } catch (error) {
    showToast(error.message || '网络异常，保存域名失败', 'error');
    await loadServerDomainBindings();
  } finally {
    serverDomainBindingSubmitting = false;
  }
}

export async function disableServerDomainBinding(bindingId, revision) {
  const confirmed = await openConfirmModal({
    title: '确认禁用受管域名',
    message: '禁用后 HomeAgent 将停止调和该受管域名，但 DNS 记录不会自动删除。确认继续？',
    confirmText: '确认禁用',
    tone: 'warning'
  });
  if (!confirmed) return;
  await transitionServerDomainBinding(bindingId, 'disable', 'POST', { expected_revision: revision }, '禁用域名失败', '已禁用受管域名');
}

export async function enableServerDomainBinding(bindingId, revision) {
  const confirmed = await openConfirmModal({
    title: '确认启用受管域名',
    message: '确认其他发布者已停止管理该域名，并由 HomeAgent 创建或更新 DNS 记录？',
    confirmText: '确认启用',
    tone: 'primary'
  });
  if (!confirmed) return;
  await transitionServerDomainBinding(bindingId, 'enable', 'POST', { expected_revision: revision, publisher_disabled_confirmed: true }, '启用域名失败', '已启用受管域名');
}

export async function deleteServerDomainBinding(bindingId, revision) {
  const confirmed = await openConfirmModal({
    title: '确认删除域名绑定',
    message: '删除绑定不会删除 Cloudflare DNS AAAA/CNAME 记录，并将释放该域名供重新绑定。确认继续？',
    confirmText: '确认删除',
    tone: 'danger'
  });
  if (!confirmed) return;
  await transitionServerDomainBinding(bindingId, '', 'DELETE', { expected_revision: revision }, '删除域名绑定失败', '已删除域名绑定');
}

async function transitionServerDomainBinding(bindingId, action, method, body, fallback, successMessage) {
  const url = `${state.serverHost}/api/v1/server/domain-bindings/${encodeURIComponent(bindingId)}${action ? `/${action}` : ''}`;
  try {
    const response = await apiFetch(url, { method, headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) });
    if (!response.ok) {
      let message = fallback;
      try {
        message = (await response.json()).error || fallback;
      } catch (_) {}
      showToast(message, 'error');
      if (response.status === 404 || response.status === 409) await loadServerDomainBindings();
      return;
    }
    if (successMessage) showToast(successMessage, 'success');
    await loadServerDomainBindings();
  } catch (error) {
    showToast(error.message === 'Unauthorized' ? '登录状态已失效' : `${fallback}：${error.message}`, 'error');
  }
}

if (typeof window !== 'undefined') {
  window.toggleServerDomainBindingType = toggleServerDomainBindingType;
  window.createServerDomainBinding = createServerDomainBinding;
  window.enableServerDomainBinding = enableServerDomainBinding;
  window.disableServerDomainBinding = disableServerDomainBinding;
  window.deleteServerDomainBinding = deleteServerDomainBinding;
}
