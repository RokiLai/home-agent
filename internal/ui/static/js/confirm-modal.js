import { requestOpenModal, requestCloseModal, registerModalCloseHook } from './modals.js';

let pendingConfirm = null;

export function closeConfirmModal(confirmed = false) {
  const current = pendingConfirm;
  pendingConfirm = null;
  if (current?.cleanup) {
    current.cleanup();
  }
  requestCloseModal('confirmActionModal');
  if (current?.resolve) {
    current.resolve(Boolean(confirmed));
  }
}

registerModalCloseHook('confirmActionModal', () => closeConfirmModal(false));

export function openConfirmModal(options = {}) {
  const {
    title = '确认操作',
    message = '',
    detail = '',
    confirmText = '确认',
    cancelText = '取消',
    tone = 'danger',
    requireText = '',
    triggerEl = null
  } = options;

  if (pendingConfirm) {
    return Promise.resolve(false);
  }

  const modal = document.getElementById('confirmActionModal');
  const submitBtn = document.getElementById('confirmModalSubmitBtn');
  if (!modal || !submitBtn) {
    const promptText = detail ? `${message}\n\n${detail}` : message;
    return Promise.resolve(typeof globalThis.confirm === 'function' ? Boolean(globalThis.confirm(promptText)) : false);
  }

  if (!requestOpenModal('confirmActionModal', triggerEl)) {
    return Promise.resolve(false);
  }

  const dialogEl = document.getElementById('confirmModalDialog');
  const titleEl = document.getElementById('confirmModalTitle');
  const messageEl = document.getElementById('confirmModalMessage');
  const detailEl = document.getElementById('confirmModalDetail');
  const typeGroupEl = document.getElementById('confirmModalTypeGroup');
  const expectedTextEl = document.getElementById('confirmModalExpectedText');
  const inputEl = document.getElementById('confirmModalInput');
  const cancelBtn = document.getElementById('cancelConfirmModalBtn');
  const closeBtn = document.getElementById('closeConfirmModalBtn');

  if (titleEl) titleEl.innerText = title;
  if (messageEl) messageEl.innerText = message;
  if (detailEl) {
    if (detail) {
      detailEl.innerText = detail;
      detailEl.classList?.remove('hidden');
    } else {
      detailEl.innerText = '';
      detailEl.classList?.add('hidden');
    }
  }
  if (cancelBtn) cancelBtn.innerText = cancelText;
  submitBtn.innerText = confirmText;

  const normalizedTone = ['primary', 'warning', 'danger'].includes(tone) ? tone : 'danger';
  if (dialogEl?.classList) {
    dialogEl.classList.remove('confirm-tone-primary', 'confirm-tone-warning', 'confirm-tone-danger');
    dialogEl.classList.add(`confirm-tone-${normalizedTone}`);
  }
  if (submitBtn.classList) {
    submitBtn.classList.remove('btn-primary', 'btn-warning', 'btn-danger');
    submitBtn.classList.add(`btn-${normalizedTone}`);
  }

  const expected = String(requireText || '').trim();
  const hasRequireText = Boolean(expected);
  if (typeGroupEl?.classList) {
    if (hasRequireText) typeGroupEl.classList.remove('hidden');
    else typeGroupEl.classList.add('hidden');
  }
  if (expectedTextEl) expectedTextEl.innerText = expected;
  if (inputEl) {
    inputEl.value = '';
    inputEl.placeholder = expected;
  }
  submitBtn.disabled = hasRequireText;

  return new Promise((resolve) => {
    const onConfirm = () => {
      if (submitBtn.disabled) return;
      closeConfirmModal(true);
    };
    const onCancel = () => closeConfirmModal(false);
    const onInput = () => {
      submitBtn.disabled = !inputEl || inputEl.value.trim() !== expected;
    };
    const onKeydown = (e) => {
      if (e?.key === 'Enter' && !submitBtn.disabled) {
        e.preventDefault?.();
        closeConfirmModal(true);
      }
    };

    submitBtn.addEventListener?.('click', onConfirm);
    cancelBtn?.addEventListener?.('click', onCancel);
    closeBtn?.addEventListener?.('click', onCancel);
    if (hasRequireText && inputEl) {
      inputEl.addEventListener?.('input', onInput);
      inputEl.addEventListener?.('keydown', onKeydown);
    }

    pendingConfirm = {
      resolve,
      cleanup() {
        submitBtn.removeEventListener?.('click', onConfirm);
        cancelBtn?.removeEventListener?.('click', onCancel);
        closeBtn?.removeEventListener?.('click', onCancel);
        if (inputEl) {
          inputEl.removeEventListener?.('input', onInput);
          inputEl.removeEventListener?.('keydown', onKeydown);
          inputEl.value = '';
        }
        submitBtn.disabled = false;
      }
    };

    if (hasRequireText && inputEl && typeof inputEl.focus === 'function') {
      inputEl.focus();
    } else if (normalizedTone === 'primary') {
      submitBtn.focus?.();
    } else {
      cancelBtn?.focus?.();
    }
  });
}
