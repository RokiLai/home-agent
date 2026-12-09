import { apiFetch } from './api.js';
import { state } from './state.js';
import { copyToClipboard, escapeHTML, showToast } from './utils.js';
import { openConfirmModal } from './confirm-modal.js';

const FILE_ACTION_ICONS = {
  download: '<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4"/><polyline points="7 10 12 15 17 10"/><line x1="12" y1="15" x2="12" y2="3"/></svg>',
  link: '<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M10 13a5 5 0 0 0 7.54.54l3-3a5 5 0 0 0-7.07-7.07l-1.72 1.71"/><path d="M14 11a5 5 0 0 0-7.54-.54l-3 3a5 5 0 0 0 7.07 7.07l1.71-1.71"/></svg>',
  trash: '<svg width="15" height="15" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><polyline points="3 6 5 6 21 6"/><path d="M19 6v14a2 2 0 0 1-2 2H7a2 2 0 0 1-2-2V6m3 0V4a2 2 0 0 1 2-2h4a2 2 0 0 1 2 2v2"/></svg>'
};

let settingsRevision = 0;
let activeFileId = '';
let latestCapacity = { quota: 0, used: 0, reserved: 0 };
let latestFiles = [];
let uploadInProgress = false;
let uploadRetryAvailable = false;

export function formatBytes(value) {
  const bytes = Number(value || 0);
  if (bytes < 1024) return `${bytes} B`;
  const units = ['KiB', 'MiB', 'GiB', 'TiB'];
  let size = bytes;
  let unit = -1;
  do { size /= 1024; unit += 1; } while (size >= 1024 && unit < units.length - 1);
  return `${Number.isInteger(size) ? size : size.toFixed(1)} ${units[unit]}`;
}

function formatDate(value) {
  if (!value) return '-';
  const date = new Date(value);
  return Number.isNaN(date.getTime()) ? '-' : date.toLocaleString();
}

export function renderFileList(data) {
  const files = Array.isArray(data?.files) ? data.files : [];
  const body = document.getElementById('filesTableBody');
  const usageText = document.getElementById('fileUsageText');
  const usageBar = document.getElementById('fileUsageBar');
  const empty = document.getElementById('fileEmptyState');
  const error = document.getElementById('fileLoadError');
  const quota = Number(data?.quota_bytes || 0);
  const used = Number(data?.used_bytes || 0);
  const reserved = Number(data?.reserved_bytes || 0);
  latestFiles = files;
  latestCapacity = { quota, used, reserved };
  if (usageText) usageText.innerText = `${formatBytes(used)} / ${formatBytes(quota)}${reserved ? `，上传预留 ${formatBytes(reserved)}` : ''}`;
  if (usageBar) usageBar.style.width = `${quota > 0 ? Math.min(100, (used + reserved) / quota * 100) : 0}%`;
  if (error) error.classList.add('hidden');
  if (empty) empty.classList.toggle('hidden', files.length !== 0);
  if (!body) return;
  body.innerHTML = files.map(file => `
    <tr>
      <td><strong class="file-name">${escapeHTML(file.name)}</strong><span class="file-hash font-mono">${escapeHTML((file.sha256 || '').slice(0, 12))}</span></td>
      <td>${formatBytes(file.size)}</td>
      <td>${escapeHTML(formatDate(file.created_at))}</td>
      <td>${escapeHTML(formatDate(file.expires_at))}</td>
      <td><div class="file-actions">
        <button class="btn btn-icon btn-secondary" title="下载文件" aria-label="下载 ${escapeHTML(file.name)}" data-file-id="${escapeHTML(file.id)}" onclick="window.downloadFile(this.dataset.fileId)">${FILE_ACTION_ICONS.download}</button>
        <button class="btn btn-icon btn-secondary" title="管理限时链接" aria-label="管理 ${escapeHTML(file.name)} 的限时链接" data-file-id="${escapeHTML(file.id)}" data-file-name="${escapeHTML(file.name)}" onclick="window.openFileLinks(this.dataset.fileId, this.dataset.fileName)">${FILE_ACTION_ICONS.link}</button>
        <button class="btn btn-icon btn-danger-ghost" title="删除文件" aria-label="删除 ${escapeHTML(file.name)}" data-file-id="${escapeHTML(file.id)}" data-file-name="${escapeHTML(file.name)}" onclick="window.deleteFile(this.dataset.fileId, this.dataset.fileName)">${FILE_ACTION_ICONS.trash}</button>
      </div></td>
    </tr>`).join('');
}

export function canUploadSize(size) {
  return latestCapacity.quota > 0 && Number(size) <= latestCapacity.quota - latestCapacity.used - latestCapacity.reserved;
}

export async function fetchFiles() {
  const error = document.getElementById('fileLoadError');
  try {
    const response = await apiFetch(`${state.serverHost}/api/v1/files`);
    if (!response.ok) throw new Error(`HTTP ${response.status}`);
    const data = await response.json();
    renderFileList(data);
    return data;
  } catch (err) {
    if (error) { error.innerText = `文件列表加载失败：${err.message}`; error.classList.remove('hidden'); }
    return null;
  }
}

function updateFileSelection() {
  const input = document.getElementById('fileUploadInput');
  const selection = document.getElementById('fileUploadSelection');
  if (!selection) return;
  const name = input?.files?.[0]?.name || '未选择文件';
  selection.innerText = name;
  selection.title = name;
}

function setUploadButton(label, disabled = false) {
  const button = document.getElementById('fileUploadBtn');
  if (!button) return;
  button.innerText = label;
  button.disabled = disabled;
}

function handleUploadButtonClick() {
  if (uploadInProgress) return;
  const input = document.getElementById('fileUploadInput');
  if (uploadRetryAvailable && input?.files?.[0]) {
    uploadSelectedFile();
    return;
  }
  input?.click();
}

export function uploadSelectedFile() {
  const input = document.getElementById('fileUploadInput');
  const progress = document.getElementById('fileUploadProgress');
  const bar = document.getElementById('fileUploadProgressBar');
  const text = document.getElementById('fileUploadProgressText');
  const file = input?.files?.[0];
  if (!file) { showToast('请选择文件'); return; }
  if (!canUploadSize(file.size)) {
    showToast(`文件超过当前剩余容量（${formatBytes(Math.max(0, latestCapacity.quota - latestCapacity.used - latestCapacity.reserved))}）`);
    uploadRetryAvailable = true;
    setUploadButton('重新上传');
    return;
  }
  const data = new FormData(); data.append('file', file);
  const xhr = new XMLHttpRequest();
  xhr.open('POST', `${state.serverHost}/api/v1/files`);
  xhr.withCredentials = !state.serverHost;
  uploadInProgress = true;
  uploadRetryAvailable = false;
  setUploadButton('上传中 0%', true);
  if (bar) bar.style.width = '0%';
  if (text) text.innerText = '';
  if (progress) progress.classList.remove('hidden');
  xhr.upload.addEventListener('progress', event => {
    if (!event.lengthComputable) return;
    const percent = Math.round(event.loaded / event.total * 100);
    if (bar) bar.style.width = `${percent}%`;
    if (text) text.innerText = `${percent}% · ${formatBytes(event.loaded)} / ${formatBytes(event.total)}`;
    setUploadButton(percent >= 100 ? '正在保存…' : `上传中 ${percent}%`, true);
  });
  xhr.upload.addEventListener('load', () => {
    if (text) text.innerText = '文件已传输，正在保存…';
    setUploadButton('正在保存…', true);
  });
  xhr.addEventListener('loadend', async () => {
    uploadInProgress = false;
    if (progress) progress.classList.add('hidden');
    if (bar) bar.style.width = '0%';
    if (text) text.innerText = '';
    if (xhr.status === 201) {
      let uploadedFile = null;
      try { uploadedFile = JSON.parse(xhr.responseText); } catch (_) {}
      if (input) input.value = '';
      uploadRetryAvailable = false;
      updateFileSelection();
      setUploadButton('选择并上传文件');
      if (uploadedFile?.id) {
        renderFileList({
          files: [uploadedFile, ...latestFiles.filter(item => item.id !== uploadedFile.id)],
          quota_bytes: latestCapacity.quota,
          used_bytes: latestCapacity.used + Number(uploadedFile.size || 0),
          reserved_bytes: 0
        });
      }
      showToast('文件上传成功');
      await fetchFiles();
    } else {
      uploadRetryAvailable = true;
      setUploadButton('重新上传');
      showToast(xhr.status === 507 ? '存储空间不足' : `上传失败（HTTP ${xhr.status || 0}）`);
    }
  });
  xhr.send(data);
}

export function downloadFile(id) {
  window.location.assign(`${state.serverHost}/api/v1/files/${encodeURIComponent(id)}/download`);
}

export async function deleteFile(id, name) {
  const confirmed = await openConfirmModal({
    title: '删除临时文件',
    message: `确认删除“${name}”？`,
    detail: '删除后不可恢复，相关限时下载链接会立即失效。',
    confirmText: '确认删除',
    tone: 'danger'
  });
  if (!confirmed) return;
  const response = await apiFetch(`${state.serverHost}/api/v1/files/${encodeURIComponent(id)}`, { method: 'DELETE' });
  if (!response.ok) { showToast(`删除失败（HTTP ${response.status}）`); return; }
  showToast('文件已删除');
  await fetchFiles();
}

let pendingRevokeLinkId = '';
let latestFileLinks = [];

function renderLinks(links) {
  latestFileLinks = Array.isArray(links) ? links : [];
  const list = document.getElementById('fileLinksList');
  if (!list) return;
  list.innerHTML = latestFileLinks.length ? latestFileLinks.map(link => {
    const isConfirming = !link.revoked_at && pendingRevokeLinkId === link.id;
    const actionHTML = link.revoked_at ? '' : (isConfirming
      ? `<div class="inline-confirm-actions"><button class="btn btn-danger btn-sm" data-link-id="${escapeHTML(link.id)}" onclick="window.revokeFileLink(this.dataset.linkId, true)">确认撤销</button><button class="btn btn-secondary btn-sm" onclick="window.cancelRevokeFileLink()">取消</button></div>`
      : `<button class="btn btn-secondary btn-sm" data-link-id="${escapeHTML(link.id)}" onclick="window.revokeFileLink(this.dataset.linkId)">撤销</button>`);
    return `<div class="file-link-row"><span>有效至 ${escapeHTML(formatDate(link.expires_at))}${link.revoked_at ? '（已撤销）' : ''}</span>${actionHTML}</div>`;
  }).join('') : '<p class="text-muted">尚未创建限时链接</p>';
}

async function loadLinks() {
  const response = await apiFetch(`${state.serverHost}/api/v1/files/${encodeURIComponent(activeFileId)}/links`);
  if (!response.ok) throw new Error(`HTTP ${response.status}`);
  renderLinks((await response.json()).links || []);
}

export async function openFileLinks(id, name) {
  activeFileId = id;
  const dialog = document.getElementById('fileLinksDialog');
  const title = document.getElementById('fileLinksTitle');
  if (title) title.innerText = `限时链接 · ${name}`;
  try { await loadLinks(); dialog?.showModal(); } catch (err) { showToast(`链接加载失败：${err.message}`); }
}

export async function createFileLink() {
  const duration = Number(document.getElementById('fileLinkDuration')?.value || 86400);
  const response = await apiFetch(`${state.serverHost}/api/v1/files/${encodeURIComponent(activeFileId)}/links`, {
    method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ expires_in_seconds: duration })
  });
  if (!response.ok) { showToast(`链接创建失败（HTTP ${response.status}）`); return; }
  const link = await response.json();
  copyToClipboard(link.download_url, '限时下载链接已复制');
  await loadLinks();
}

export function cancelRevokeFileLink() {
  pendingRevokeLinkId = '';
  renderLinks(latestFileLinks);
}

export async function revokeFileLink(linkId, confirmed = false) {
  if (!confirmed) {
    pendingRevokeLinkId = linkId;
    renderLinks(latestFileLinks);
    return;
  }
  pendingRevokeLinkId = '';
  const response = await apiFetch(`${state.serverHost}/api/v1/files/${encodeURIComponent(activeFileId)}/links/${encodeURIComponent(linkId)}`, { method: 'DELETE' });
  if (!response.ok) { showToast(`撤销失败（HTTP ${response.status}）`); return; }
  await loadLinks();
}

export function renderFileSettings(data, user = state.currentUser) {
  const input = document.getElementById('fileRetentionDaysInput');
  const button = document.getElementById('saveFileSettingsBtn');
  const usage = document.getElementById('fileSettingsUsage');
  const readonlyHint = document.getElementById('fileSettingsReadonlyHint');
  const isOwner = user?.role === 'owner';
  const isReadOnly = Boolean(user?.role && !isOwner);
  settingsRevision = Number(data?.revision || 0);
  if (input) { input.value = Number(data?.retention_days || 7); input.disabled = !isOwner; }
  if (button) button.disabled = !isOwner;
  if (readonlyHint?.classList) {
    if (isReadOnly) readonlyHint.classList.remove('hidden');
    else readonlyHint.classList.add('hidden');
  }
  if (usage) usage.innerText = `${formatBytes(data?.used_bytes)} / ${formatBytes(data?.quota_bytes)}`;
}

export async function loadFileSettings() {
  const response = await apiFetch(`${state.serverHost}/api/v1/files/settings`);
  if (!response.ok) throw new Error(`HTTP ${response.status}`);
  renderFileSettings(await response.json());
}

let fileSettingsSaving = false;

export async function saveFileSettings() {
  if (fileSettingsSaving) return;
  const input = document.getElementById('fileRetentionDaysInput');
  const button = document.getElementById('saveFileSettingsBtn');
  const feedback = document.getElementById('fileRetentionFeedback');
  const rawVal = String(input?.value ?? '').trim();
  const retentionDays = Number(rawVal);

  if (rawVal === '' || !Number.isInteger(retentionDays) || retentionDays < 1 || retentionDays > 365) {
    input?.setAttribute?.('aria-invalid', 'true');
    if (feedback) feedback.textContent = '请输入 1–365 之间的整数天数';
    showToast('请输入 1–365 之间的整数天数', 'error');
    return;
  }

  fileSettingsSaving = true;
  input?.removeAttribute?.('aria-invalid');
  if (feedback) feedback.textContent = '正在保存…';
  if (button) {
    button.disabled = true;
    button.textContent = '保存中...';
  }

  try {
    const response = await apiFetch(`${state.serverHost}/api/v1/files/settings`, {
      method: 'PUT', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ retention_days: retentionDays, revision: settingsRevision })
    });
    if (!response.ok) {
      if (feedback) feedback.textContent = `保存失败（HTTP ${response.status}）`;
      showToast(`设置保存失败（HTTP ${response.status}）`, 'error');
      return;
    }
    showToast('文件保留设置已保存', 'success');
    if (feedback) feedback.textContent = '已保存';
    await loadFileSettings();
  } catch (err) {
    if (feedback) feedback.textContent = `保存失败：${err.message}`;
    showToast(`设置保存失败：${err.message}`, 'error');
  } finally {
    fileSettingsSaving = false;
    if (button) {
      button.textContent = '保存设置';
      button.disabled = state.currentUser?.role !== 'owner';
    }
  }
}

export function initFileShare() {
  document.getElementById('fileUploadInput')?.addEventListener('change', () => {
    uploadRetryAvailable = false;
    updateFileSelection();
    if (document.getElementById('fileUploadInput')?.files?.[0]) uploadSelectedFile();
  });
  document.getElementById('fileUploadBtn')?.addEventListener('click', handleUploadButtonClick);
  document.getElementById('createFileLinkBtn')?.addEventListener('click', createFileLink);
  document.getElementById('closeFileLinksBtn')?.addEventListener('click', () => document.getElementById('fileLinksDialog')?.close());
  document.getElementById('saveFileSettingsBtn')?.addEventListener('click', saveFileSettings);
  window.downloadFile = downloadFile;
  window.deleteFile = deleteFile;
  window.openFileLinks = openFileLinks;
  window.revokeFileLink = revokeFileLink;
  window.cancelRevokeFileLink = cancelRevokeFileLink;
}
