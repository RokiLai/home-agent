export function getHealthStatusMeta(status, reasonsCount = 0) {
  switch (status) {
    case 'healthy':
      return {
        code: 'HEALTHY',
        label: '健康',
        shortLabel: '健康',
        className: 'health-healthy'
      };
    case 'degraded':
      return {
        code: 'DEGRADED',
        label: reasonsCount > 0 ? `异常 (${reasonsCount})` : '异常',
        shortLabel: '异常',
        className: 'health-degraded'
      };
    case 'offline':
      return {
        code: 'OFFLINE',
        label: '离线',
        shortLabel: '离线',
        className: 'health-offline'
      };
    default:
      return {
        code: 'UNKNOWN',
        label: '未知',
        shortLabel: '未知',
        className: 'health-unknown'
      };
  }
}

export function getSyncStatusMeta(syncStatus) {
  switch (syncStatus) {
    case 'synced':
      return {
        code: 'SYNCED',
        label: '已同步',
        className: 'status-synced',
        title: 'SSH 密钥已同步 (SYNCED)'
      };
    case 'error':
      return {
        code: 'ERROR',
        label: '同步失败',
        className: 'status-error',
        title: 'SSH 密钥同步失败 (ERROR)'
      };
    default:
      return {
        code: 'PENDING',
        label: '待同步',
        className: 'status-pending',
        title: 'SSH 密钥待同步 (PENDING)'
      };
  }
}

const DOMAIN_CONFIG_STATE_LABELS = {
  observing: '观察中',
  enabled: '已启用',
  disabled: '已禁用',
  deleted: '已删除'
};

const DOMAIN_RUNTIME_STATE_LABELS = {
  waiting_report: '等待上报',
  synced: '已同步',
  pending: '待同步',
  drifted: '记录漂移',
  error: '同步异常',
  failed: '同步失败',
  updating: '同步中',
  disabled: '已停用'
};

export function formatDomainBindingState(configState, runtimeState) {
  const cfg = configState || '';
  const run = runtimeState || '';
  const configLabel = DOMAIN_CONFIG_STATE_LABELS[cfg] || cfg || '未知';
  const runtimeLabel = DOMAIN_RUNTIME_STATE_LABELS[run] || run || '未知';
  return {
    text: `${configLabel} · ${runtimeLabel}`,
    raw: `${cfg} / ${run}`
  };
}
