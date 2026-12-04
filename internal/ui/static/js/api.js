import { state } from './state.js';

let onAuthFailure = null;

export function setAuthFailureHandler(fn) {
  onAuthFailure = fn;
}

export async function apiFetch(url, options = {}) {
  const reqAuthEpoch = state.authEpoch || 0;
  const reqUserId = state.currentUser?.id || '';
  const reqAuthenticated = Boolean(state.isAuthenticated);
  options.credentials = 'same-origin';
  const res = await fetch(url, options);
  if (res.status === 401) {
    const sameContext =
      (state.authEpoch || 0) === reqAuthEpoch &&
      (state.currentUser?.id || '') === reqUserId &&
      Boolean(state.isAuthenticated) === reqAuthenticated;
    if (sameContext) {
      state.authEpoch = (state.authEpoch || 0) + 1;
      state.isAuthenticated = false;
      if (onAuthFailure) {
        onAuthFailure();
      }
    }
    throw new Error('Unauthorized');
  }
  return res;
}
