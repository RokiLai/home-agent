export const THEME_STORAGE_KEY = 'homeagent_theme';

export function getStoredTheme() {
  try {
    if (typeof localStorage !== 'undefined' && typeof localStorage.getItem === 'function') {
      return localStorage.getItem(THEME_STORAGE_KEY) === 'dark' ? 'dark' : 'light';
    }
  } catch (_) {}
  return 'light';
}

export function applyTheme(theme) {
  const normalized = theme === 'dark' ? 'dark' : 'light';
  if (typeof document !== 'undefined') {
    const root = document.documentElement;
    if (root) {
      if (root.dataset) root.dataset.theme = normalized;
      if (typeof root.setAttribute === 'function') {
        root.setAttribute('data-theme', normalized);
      }
    }
    const btn = typeof document.getElementById === 'function' ? document.getElementById('themeToggleBtn') : null;
    if (btn) {
      const nextLabel = normalized === 'dark' ? '切换到浅色主题' : '切换到深色主题';
      if (btn.dataset) btn.dataset.theme = normalized;
      btn.title = nextLabel;
      if (typeof btn.setAttribute === 'function') {
        btn.setAttribute('aria-label', nextLabel);
        btn.setAttribute('aria-pressed', normalized === 'dark' ? 'true' : 'false');
      }
    }
  }
  return normalized;
}

export function toggleTheme() {
  const current = (typeof document !== 'undefined' && document.documentElement?.dataset?.theme) || getStoredTheme();
  const next = current === 'dark' ? 'light' : 'dark';
  try {
    if (typeof localStorage !== 'undefined' && typeof localStorage.setItem === 'function') {
      localStorage.setItem(THEME_STORAGE_KEY, next);
    }
  } catch (_) {}
  return applyTheme(next);
}

export function initTheme() {
  const active = applyTheme(getStoredTheme());
  if (typeof document !== 'undefined' && typeof document.getElementById === 'function') {
    const btn = document.getElementById('themeToggleBtn');
    if (btn && typeof btn.addEventListener === 'function' && btn.dataset?.themeBound !== 'true') {
      if (btn.dataset) btn.dataset.themeBound = 'true';
      btn.addEventListener('click', () => {
        toggleTheme();
      });
    }
  }
  return active;
}
