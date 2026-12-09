import { state } from './state.js';
import { apiFetch } from './api.js';
import { escapeHTML, showToast, addLog, getOSInfo, filterAndClassifyIPs, setHTMLIfChanged } from './utils.js';

function setOnboardingTokenUIState({ error = false, copyEnabled = true } = {}) {
  const statusBar = document.getElementById('claimTokenStatusBar');
  statusBar?.classList?.toggle('is-error', Boolean(error));
  const copyBtn = document.getElementById('copyCommandBtn');
  if (copyBtn) copyBtn.disabled = !copyEnabled;
  const dashCopyBtn = document.getElementById('dashboardCopyBtn');
  if (dashCopyBtn) dashCopyBtn.disabled = !copyEnabled;
}

export function resetOnboardingWatch() {
  state.onboardingBaselineIds = null;
  state.onboardingDetectedDevices = [];
  state.claimTokenConsumed = false;
  const statusBar = document.getElementById('claimTokenStatusBar');
  statusBar?.classList?.remove('is-consumed', 'is-error');
  const banner = document.getElementById('onboardingFeedbackBanner');
  if (banner) {
    banner.classList?.add('hidden');
    banner.classList?.remove('is-waiting', 'is-detected');
    banner.innerHTML = '';
  }
}

export function renderOnboardingFeedback() {
  const banner = document.getElementById('onboardingFeedbackBanner');
  if (!banner) return;

  if (!state.isAuthenticated || state.currentUser?.role === 'viewer') {
    banner.classList?.add('hidden');
    banner.classList?.remove('is-waiting', 'is-detected');
    banner.innerHTML = '';
    return;
  }

  const detected = Array.isArray(state.onboardingDetectedDevices) ? state.onboardingDetectedDevices : [];
  if (detected.length > 0) {
    banner.classList?.remove('hidden', 'is-waiting');
    banner.classList?.add('is-detected');
    const itemsHTML = detected.map(dev => {
      const displayName = (dev.alias && dev.alias.trim()) || dev.hostname || dev.id;
      const osInfo = getOSInfo(dev.os);
      const { ipv4, ipv6 } = filterAndClassifyIPs(dev.addresses);
      const primaryIP = ipv4[0] || ipv6[0] || '';
      const meta = [osInfo.name, dev.arch || '', primaryIP].filter(Boolean).join(' · ');
      return `
        <div class="onboarding-detected-item">
          <div class="onboarding-detected-info">
            <span class="onboarding-detected-name">${escapeHTML(displayName)}</span>
            ${meta ? `<span class="onboarding-detected-meta font-mono text-muted">${escapeHTML(meta)}</span>` : ''}
          </div>
          <a href="#/devices/${encodeURIComponent(dev.id)}/overview" class="btn btn-primary btn-sm">查看设备 &rarr;</a>
        </div>
      `;
    }).join('');

    const html = `
      <div class="onboarding-feedback-header">
        <div>
          <div class="onboarding-feedback-title">新设备已成功接入（共 ${detected.length} 台）</div>
          <div class="onboarding-feedback-subtitle">当前单次凭据已被使用并自动失效；如需继续接入其他主机，请生成新凭据。</div>
        </div>
        <button type="button" id="btnOnboardingNextDevice" class="btn btn-secondary btn-sm">生成新凭据接入下一台</button>
      </div>
      <div class="onboarding-detected-list">${itemsHTML}</div>
    `;
    setHTMLIfChanged(banner, html);

    const nextBtn = document.getElementById('btnOnboardingNextDevice') || banner.querySelector?.('#btnOnboardingNextDevice');
    if (nextBtn && typeof nextBtn.addEventListener === 'function' && !nextBtn.dataset?.bound) {
      if (nextBtn.dataset) nextBtn.dataset.bound = 'true';
      nextBtn.addEventListener('click', async () => {
        nextBtn.disabled = true;
        const ok = await fetchOrRefreshClaimToken();
        if (ok) {
          showToast('已生成新的 Claim Token，可继续接入下一台设备', 'success');
        } else {
          nextBtn.disabled = false;
          showToast('生成新凭据失败，请重试', 'error');
        }
      });
    }
    return;
  }

  if (state.currentClaimToken && !state.claimTokenConsumed) {
    banner.classList?.remove('hidden', 'is-detected');
    banner.classList?.add('is-waiting');
    setHTMLIfChanged(banner, `
      <div class="onboarding-waiting-row">
        <span class="pulse-dot"></span>
        <span>正在等待新设备接入（每 4 秒自动检测），在目标主机执行上方命令后将自动显示接入结果。</span>
      </div>
    `);
    return;
  }

  banner.classList?.add('hidden');
  banner.classList?.remove('is-waiting', 'is-detected');
  setHTMLIfChanged(banner, '');
}

export function beginOnboardingWatch() {
  if (!state.isAuthenticated || state.currentUser?.role === 'viewer') {
    resetOnboardingWatch();
    return;
  }
  state.onboardingDetectedDevices = [];
  state.claimTokenConsumed = false;
  state.onboardingBaselineIds = state.devicesLoaded
    ? new Set((state.devices || []).map(dev => dev.id).filter(Boolean))
    : null;
  document.getElementById('claimTokenStatusBar')?.classList?.remove('is-consumed');
  renderOnboardingFeedback();
}

export function checkOnboardingNewDevices() {
  if (!state.isAuthenticated || state.currentPage !== 'onboarding' || state.currentUser?.role === 'viewer') {
    return [];
  }
  if (!state.devicesLoaded) return [];

  const currentDevices = Array.isArray(state.devices) ? state.devices : [];
  if (state.onboardingBaselineIds === null) {
    state.onboardingBaselineIds = new Set(currentDevices.map(dev => dev.id).filter(Boolean));
    renderOnboardingFeedback();
    return [];
  }

  const newlyAdded = currentDevices.filter(dev => dev?.id && !state.onboardingBaselineIds.has(dev.id));
  if (newlyAdded.length === 0) return [];

  const detectedIds = new Set((state.onboardingDetectedDevices || []).map(dev => dev.id));
  newlyAdded.forEach(dev => {
    state.onboardingBaselineIds.add(dev.id);
    if (!detectedIds.has(dev.id)) {
      detectedIds.add(dev.id);
      state.onboardingDetectedDevices.push(dev);
    }
  });

  state.claimTokenConsumed = true;
  if (state.claimCountdownTimer) {
    clearInterval(state.claimCountdownTimer);
    state.claimCountdownTimer = null;
  }
  const claimTokenCountdown = document.getElementById('claimTokenCountdown');
  if (claimTokenCountdown) {
    claimTokenCountdown.textContent = '当前单次凭据已被新设备使用，接入下一台请点击右侧「刷新凭据」';
  }
  document.getElementById('claimTokenStatusBar')?.classList?.add('is-consumed');

  renderOnboardingFeedback();

  const firstName = (newlyAdded[0].alias && newlyAdded[0].alias.trim()) || newlyAdded[0].hostname || newlyAdded[0].id;
  const notice = newlyAdded.length === 1
    ? `新设备「${firstName}」已成功接入`
    : `检测到 ${newlyAdded.length} 台新设备已成功接入`;
  showToast(notice, 'success');
  addLog('success', notice);
  return newlyAdded;
}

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
      if (data && data.token) {
        const parsedExpires = data.expires_at ? new Date(data.expires_at) : null;
        state.currentClaimToken = data.token;
        state.claimTokenExpiresAt = parsedExpires && !Number.isNaN(parsedExpires.getTime()) ? parsedExpires : null;
        state.claimTokenConsumed = false;
        setOnboardingTokenUIState({ error: false, copyEnabled: true });
        startClaimCountdown();
        updateInstallCommand();
        if (state.currentPage === 'onboarding') {
          beginOnboardingWatch();
        } else {
          renderOnboardingFeedback();
        }
        return true;
      }
    }
    if (res.status === 403) {
      if (!isContextCurrent()) return false;
      if (claimTokenCountdown) claimTokenCountdown.textContent = '当前账号无权生成接入凭据';
      if (!state.currentClaimToken) {
        if (installCode) installCode.innerText = '当前账号无权生成设备接入凭据';
        if (dashboardInstallPreviewCode) dashboardInstallPreviewCode.innerText = '当前账号无权生成设备接入凭据';
        setOnboardingTokenUIState({ error: true, copyEnabled: false });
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
    if (installCode) installCode.innerText = '暂时无法生成安装命令，请点击上方「刷新凭据」重试';
    if (dashboardInstallPreviewCode) dashboardInstallPreviewCode.innerText = '暂时无法生成安装命令，请前往接入向导点击「刷新凭据」重试';
    setOnboardingTokenUIState({ error: true, copyEnabled: false });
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
    setOnboardingTokenUIState({ error: true, copyEnabled: false });
    return false;
  }
  if (!state.currentClaimToken || state.claimTokenConsumed || (state.claimTokenExpiresAt && new Date() > state.claimTokenExpiresAt)) {
    return fetchOrRefreshClaimToken();
  }
  updateInstallCommand();
  renderOnboardingFeedback();
  return true;
}

export function startClaimCountdown() {
  const claimTokenCountdown = document.getElementById('claimTokenCountdown');
  const statusBar = document.getElementById('claimTokenStatusBar');
  if (state.claimCountdownTimer) {
    clearInterval(state.claimCountdownTimer);
    state.claimCountdownTimer = null;
  }
  if (state.claimTokenConsumed) {
    statusBar?.classList?.add('is-consumed');
    if (claimTokenCountdown) {
      claimTokenCountdown.textContent = '当前单次凭据已被新设备使用，接入下一台请点击右侧「刷新凭据」';
    }
    return;
  }
  statusBar?.classList?.remove('is-consumed');
  if (!(state.claimTokenExpiresAt instanceof Date) || Number.isNaN(state.claimTokenExpiresAt.getTime())) {
    if (claimTokenCountdown) claimTokenCountdown.textContent = '暂无有效凭据';
    return;
  }
  function tick() {
    if (!claimTokenCountdown) return;
    if (state.claimTokenConsumed) {
      claimTokenCountdown.textContent = '当前单次凭据已被新设备使用，接入下一台请点击右侧「刷新凭据」';
      if (state.claimCountdownTimer) {
        clearInterval(state.claimCountdownTimer);
        state.claimCountdownTimer = null;
      }
      return;
    }
    if (!(state.claimTokenExpiresAt instanceof Date) || Number.isNaN(state.claimTokenExpiresAt.getTime())) {
      claimTokenCountdown.textContent = '暂无有效凭据';
      if (state.claimCountdownTimer) {
        clearInterval(state.claimCountdownTimer);
        state.claimCountdownTimer = null;
      }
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
      setOnboardingTokenUIState({ error: true, copyEnabled: false });
      if (state.claimCountdownTimer) {
        clearInterval(state.claimCountdownTimer);
        state.claimCountdownTimer = null;
      }
    }
  }
  tick();
  if (state.claimTokenExpiresAt - new Date() > 0) {
    state.claimCountdownTimer = setInterval(tick, 1000);
  }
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
