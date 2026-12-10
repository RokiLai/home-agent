// One in-flight request per resource; manual refresh and visibility changes use
// the same scheduler as the periodic poll.
export function startPolling({ state, fetchDevices, fetchGitHubStatus, fetchCommands, fetchUsersList }, {
  document = globalThis.document,
  setInterval = globalThis.setInterval,
  clearInterval = globalThis.clearInterval,
  now = Date.now
} = {}) {
  const pending = new Map();
  let lastGitHubAt = -Infinity;
  let stopped = false;

  function run(name, fetcher) {
    if (pending.has(name)) return pending.get(name);
    const request = Promise.resolve().then(fetcher).finally(() => pending.delete(name));
    pending.set(name, request);
    return request;
  }

  async function refresh({ force = false } = {}) {
    if (stopped || !state.isAuthenticated || document.visibilityState === 'hidden') return;
    const requests = [run('devices', fetchDevices), run('commands', fetchCommands)];
    const settings = state.currentPage === 'settings';
    const canPollGitHub = !state.currentUser || !state.currentUser.role || state.currentUser.role === 'owner';
    if (canPollGitHub && (force || (settings && ['access', 'github', 'all'].includes(state.currentSettingsSection)) || now() - lastGitHubAt >= 60000)) {
      lastGitHubAt = now();
      requests.push(run('github', fetchGitHubStatus));
    }
    if ((state.currentPage === 'users' || (settings && ['access', 'users', 'all'].includes(state.currentSettingsSection))) && state.currentUser?.role === 'owner') {
      requests.push(run('users', fetchUsersList));
    }
    await Promise.allSettled(requests);
  }

  const onVisibilityChange = () => {
    if (document.visibilityState !== 'hidden') void refresh({ force: true });
  };
  document.addEventListener('visibilitychange', onVisibilityChange);
  const timer = setInterval(() => { void refresh(); }, 4000);
  return {
    refresh,
    stop() {
      stopped = true;
      clearInterval(timer);
      document.removeEventListener('visibilitychange', onVisibilityChange);
    }
  };
}
