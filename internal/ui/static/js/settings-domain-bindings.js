import { state } from './state.js';
import { showToast, escapeHTML } from './utils.js';
import { apiFetch } from './api.js';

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
