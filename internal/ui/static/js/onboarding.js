import { state } from './state.js';
import { apiFetch } from './api.js';

export async function fetchOrRefreshClaimToken() {
  if (!state.isAuthenticated) return false;
  const reqAuthEpoch = state.authEpoch || 0;
  const reqUserId = state.currentUser?.id || '';
  const reqSeq = (state.claimTokenRequestSeq || 0) + 1;
  state.claimTokenRequestSeq = reqSeq;
  const isContextCurrent = () =>
    Boolean(state.isAuthenticated) &&
    (state.authEpoch || 0) === reqAuthEpoch &&
    (state.currentUser?.id || '') === reqUserId &&
    state.claimTokenRequestSeq === reqSeq;

  const claimTokenCountdown = document.getElementById('claimTokenCountdown');
  const installCode = document.getElementById('installCommandCode');
  const dashboardInstallPreviewCode = document.getElementById('dashboardInstallPreviewCode');
  try {
    const res = await apiFetch(`${state.serverHost}/api/v1/enrollment-tokens`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        ttl_seconds: 900,
        max_uses: 1,
        description: 'Web Console Quick Onboarding'
      })
    });
    if (!isContextCurrent()) return false;
    if (res.ok) {
      const data = await res.json();
      if (!isContextCurrent()) return false;
      state.currentClaimToken = data.token || '';
      state.claimTokenExpiresAt = new Date(data.expires_at);
      startClaimCountdown();
      updateInstallCommand();
      return Boolean(state.currentClaimToken);
    }
    if (res.status === 403) {
      if (!isContextCurrent()) return false;
      if (claimTokenCountdown) claimTokenCountdown.textContent = '当前账号无权生成接入凭据';
      if (!state.currentClaimToken) {
        if (installCode) installCode.innerText = '当前账号无权生成设备接入凭据';
        if (dashboardInstallPreviewCode) dashboardInstallPreviewCode.innerText = '当前账号无权生成设备接入凭据';
      }
      return false;
    }
  } catch (err) {
    if (!isContextCurrent()) return false;
    console.error('Failed to generate claim token:', err);
  }
  if (!isContextCurrent()) return false;
  if (claimTokenCountdown) claimTokenCountdown.textContent = '暂时无法生成接入凭据，请点击右侧「刷新凭据」重试';
  if (!state.currentClaimToken) {
    if (installCode) installCode.innerText = '暂时无法生成安装命令，请前往接入向导重试';
    if (dashboardInstallPreviewCode) dashboardInstallPreviewCode.innerText = '暂时无法生成安装命令，请点击接入向导重试';
  }
  return false;
}

export async function ensureInstallCommandReady() {
  if (!state.isAuthenticated) return false;
  if (state.currentUser?.role === 'viewer') {
    const claimTokenCountdown = document.getElementById('claimTokenCountdown');
    const installCode = document.getElementById('installCommandCode');
    const dashboardInstallPreviewCode = document.getElementById('dashboardInstallPreviewCode');
    if (claimTokenCountdown) claimTokenCountdown.textContent = '只读访客无法生成设备接入凭据';
    if (installCode) installCode.innerText = '只读访客无法生成设备接入凭据';
    if (dashboardInstallPreviewCode) dashboardInstallPreviewCode.innerText = '只读访客无法生成设备接入凭据';
    return false;
  }
  if (!state.currentClaimToken || (state.claimTokenExpiresAt && new Date() > state.claimTokenExpiresAt)) {
    return fetchOrRefreshClaimToken();
  }
  updateInstallCommand();
  return true;
}

export function startClaimCountdown() {
  const claimTokenCountdown = document.getElementById('claimTokenCountdown');
  if (state.claimCountdownTimer) clearInterval(state.claimCountdownTimer);
  function tick() {
    if (!claimTokenCountdown) return;
    if (!state.claimTokenExpiresAt) {
      claimTokenCountdown.textContent = '暂无有效凭据';
      return;
    }
    const now = new Date();
    const diffSec = Math.max(0, Math.floor((state.claimTokenExpiresAt - now) / 1000));
    if (diffSec > 0) {
      const m = Math.floor(diffSec / 60);
      const s = diffSec % 60;
      claimTokenCountdown.textContent = `凭据有效倒计时: ${m}分${s < 10 ? '0' : ''}${s}秒 (单次有效)`;
    } else {
      claimTokenCountdown.textContent = '凭据已过期，请点击右侧「刷新凭据」重新生成';
    }
  }
  tick();
  state.claimCountdownTimer = setInterval(tick, 1000);
}

export function updateInstallCommand() {
  const installCode = document.getElementById('installCommandCode');
  const dashboardInstallPreviewCode = document.getElementById('dashboardInstallPreviewCode');
  let cmd = '';
  const host = state.publicUrl || state.serverHost || window.location.origin;
  const token = state.currentClaimToken || '<CLAIM_TOKEN>';
  const isDefaultServer = (host === 'https://homeagent.rokilai.online');
  const serverPrefix = isDefaultServer ? '' : `HOMEAGENT_SERVER="${host}" `;
  const psServerPrefix = isDefaultServer ? '' : `$env:HOMEAGENT_SERVER="${host}"; `;

  if (state.activeOSTab === 'darwin' || state.activeOSTab === 'linux' || state.activeOSTab === 'openwrt') {
    cmd = `curl -fsSL https://raw.githubusercontent.com/RokiLai/home-agent/main/scripts/install.sh | ${serverPrefix}HOMEAGENT_CLAIM_TOKEN="${token}" sh`;
  } else if (state.activeOSTab === 'windows') {
    cmd = `${psServerPrefix}$env:HOMEAGENT_CLAIM_TOKEN="${token}"; irm https://raw.githubusercontent.com/RokiLai/home-agent/main/scripts/install.ps1 | iex`;
  }

  if (installCode) installCode.innerText = cmd;
  if (dashboardInstallPreviewCode) {
    dashboardInstallPreviewCode.innerText = `curl -fsSL https://raw.githubusercontent.com/RokiLai/home-agent/main/scripts/install.sh | ${serverPrefix}HOMEAGENT_CLAIM_TOKEN="${token}" sh`;
  }
}
