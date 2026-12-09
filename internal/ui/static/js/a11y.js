import { copyToClipboard } from './utils.js';

export function syncTablistSelection(tabs, isActiveFn) {
  if (!tabs || typeof tabs.forEach !== 'function') return;
  tabs.forEach(tab => {
    if (!tab) return;
    const isActive = Boolean(isActiveFn(tab));
    if (tab.classList) {
      if (isActive) tab.classList.add('active');
      else tab.classList.remove('active');
    }
    if (typeof tab.setAttribute === 'function') {
      tab.setAttribute('aria-selected', isActive ? 'true' : 'false');
      tab.setAttribute('tabindex', isActive ? '0' : '-1');
    } else {
      tab.tabIndex = isActive ? 0 : -1;
    }
  });
}

export function bindTablistKeyboardNav(root = document) {
  if (!root || typeof root.querySelectorAll !== 'function') return;
  root.querySelectorAll('[role="tablist"]').forEach(tablist => {
    if (!tablist || typeof tablist.addEventListener !== 'function') return;
    if (tablist.dataset?.tablistBound === 'true') return;
    if (tablist.dataset) tablist.dataset.tablistBound = 'true';

    tablist.addEventListener('keydown', (e) => {
      const key = e?.key;
      if (!['ArrowRight', 'ArrowLeft', 'Home', 'End'].includes(key)) return;
      if (typeof tablist.querySelectorAll !== 'function') return;

      const tabs = Array.from(tablist.querySelectorAll('[role="tab"]')).filter(tab => {
        if (!tab || tab.disabled) return false;
        if (tab.classList?.contains?.('hidden')) return false;
        if (typeof tab.getAttribute === 'function' && tab.getAttribute('aria-hidden') === 'true') return false;
        return true;
      });
      if (tabs.length === 0) return;

      const targetTabEl = e.target?.closest ? (e.target.closest('[role="tab"]') || e.target) : e.target;
      const currentIdx = tabs.indexOf(targetTabEl);
      if (currentIdx < 0) return;

      let nextIdx = currentIdx;
      if (key === 'ArrowRight') nextIdx = (currentIdx + 1) % tabs.length;
      else if (key === 'ArrowLeft') nextIdx = (currentIdx - 1 + tabs.length) % tabs.length;
      else if (key === 'Home') nextIdx = 0;
      else if (key === 'End') nextIdx = tabs.length - 1;

      const nextTab = tabs[nextIdx];
      if (!nextTab) return;
      e.preventDefault?.();
      nextTab.focus?.();
      nextTab.click?.();
    });
  });
}

export function bindCopyChipKeyboard(root = document) {
  if (!root || typeof root.querySelectorAll !== 'function') return;
  root.querySelectorAll('.btn-copy-ip').forEach(chip => {
    if (!chip) return;
    const role = typeof chip.getAttribute === 'function' ? chip.getAttribute('role') : chip.role;
    const tabindex = typeof chip.getAttribute === 'function' ? chip.getAttribute('tabindex') : chip.tabindex;
    if (typeof chip.setAttribute === 'function') {
      if (!role) chip.setAttribute('role', 'button');
      if (tabindex === null || tabindex === undefined || tabindex === '') chip.setAttribute('tabindex', '0');
    } else {
      if (!chip.role) chip.role = 'button';
      if (chip.tabIndex === undefined) chip.tabIndex = 0;
    }

    if (typeof chip.addEventListener !== 'function') return;
    if (chip.dataset?.copyKeyBound === 'true') return;
    if (chip.dataset) chip.dataset.copyKeyBound = 'true';

    chip.addEventListener('keydown', (e) => {
      if (e?.key !== 'Enter' && e?.key !== ' ') return;
      e.preventDefault?.();
      e.stopPropagation?.();
      const value = chip.dataset?.ip || '';
      if (value) {
        copyToClipboard(value, chip.dataset?.copyMsg || 'IP 已复制');
      }
    });
  });
}
