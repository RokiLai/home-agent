import { state } from './state.js';
import { showToast } from './utils.js';
import { apiFetch } from './api.js';

let detectRequestSeq = 0;

function updateServerIPv6EndpointURL() {
  const input = document.getElementById('serverIPv6EndpointInput');
  if (!input) return;
  let base = state.serverHost || (typeof window !== 'undefined' && window.location ? window.location.origin : '');
  if (!base) base = 'http://127.0.0.1:8080';
  input.value = `${base.replace(/\/+$/, '')}/api/v1/server/ipv6`;
}

export function initServerNetworkEvents() {
  const redetectBtn = document.getElementById('serverNetworkRedetectBtn');
  const copyBtn = document.getElementById('copyServerIPv6EndpointBtn');
  const endpointInput = document.getElementById('serverIPv6EndpointInput');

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

function renderServerNetworkStatus(data) {
  const badgeEl = document.getElementById('serverNetworkStatusBadge');
  if (!badgeEl) return;

  badgeEl.className = 'badge settings-status-badge';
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

async function detectServerNetwork(interactive = false) {
  const reqSeq = ++detectRequestSeq;
  const ifaceEl = document.getElementById('serverNetworkResolvedInterface');
  const addressEl = document.getElementById('serverNetworkResolvedAddress');
  const messageEl = document.getElementById('serverNetworkDetectionMessage');
  const badgeEl = document.getElementById('serverNetworkStatusBadge');

  const curIface = ifaceEl ? ifaceEl.textContent.trim() : '';
  const curAddr = addressEl ? addressEl.textContent.trim() : '';
  const hasResolved = Boolean(curIface && curIface !== '-' && curIface !== '探测中' && curAddr && curAddr !== '未解析' && curAddr !== '探测中');

  if (interactive || !hasResolved) {
    if (ifaceEl) ifaceEl.textContent = '探测中';
    if (addressEl) addressEl.textContent = '探测中';
    if (badgeEl) {
      badgeEl.className = 'badge badge-info settings-status-badge';
      badgeEl.textContent = '探测中';
    }
  }

  try {
    const res = await apiFetch(`${state.serverHost}/api/v1/server/network/candidates`);
    const data = await res.json();
    if (reqSeq !== detectRequestSeq) return false;
    if (!res.ok || data.status !== 'ready') {
      if (ifaceEl) ifaceEl.textContent = data.resolved_interface || '-';
      if (addressEl) addressEl.textContent = '未解析';
      const errMsg = (data.errors || ['自动解析失败']).join('；');
      if (messageEl) messageEl.textContent = errMsg;
      if (badgeEl) {
        badgeEl.className = data.status === 'no_address'
          ? 'badge badge-warning settings-status-badge'
          : 'badge badge-danger settings-status-badge';
        badgeEl.textContent = data.status === 'no_address' ? '无有效 IPv6' : '探测失败';
      }
      if (interactive) {
        showToast(errMsg, 'error');
      }
      return false;
    }

    if (ifaceEl) ifaceEl.textContent = data.resolved_interface || '-';
    if (addressEl) addressEl.textContent = data.resolved_address || '未解析';
    if (messageEl) messageEl.textContent = '已按当前默认 IPv6 路由和稳定地址筛选规则自动确定。';
    if (badgeEl) {
      badgeEl.className = 'badge badge-success settings-status-badge';
      badgeEl.textContent = '探测正常';
    }
    if (interactive) {
      showToast('网络探测完成', 'success');
    }
    return true;
  } catch (err) {
    if (reqSeq !== detectRequestSeq) return false;
    if (ifaceEl) ifaceEl.textContent = '-';
    if (addressEl) addressEl.textContent = '未解析';
    const errMsg = `探测异常: ${err.message}`;
    if (messageEl) messageEl.textContent = errMsg;
    if (badgeEl) {
      badgeEl.className = 'badge badge-danger settings-status-badge';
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
    if (res.status === 403 || !res.ok) {
      return;
    }
    const data = await res.json();
    renderServerNetworkStatus(data);
    await detectServerNetwork(false);
  } catch (err) {
    // 忽略加载异常
  }
}
