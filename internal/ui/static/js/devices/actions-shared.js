import { createIdempotencyKey } from '../idempotency.mjs';
import { state } from '../state.js';

export function commandHeaders(idempotencyKey = createIdempotencyKey()) {
  return { 'Content-Type': 'application/json', 'Idempotency-Key': idempotencyKey };
}

export function resolveDeviceConfirmTarget(deviceId, hostname = '', alias = '', devices = state.devices) {
  const dev = (devices || []).find(item => item.id === deviceId);
  const effectiveAlias = (alias || dev?.alias || '').trim();
  const effectiveHostname = (hostname || dev?.hostname || '').trim();
  const confirmTarget = effectiveAlias || effectiveHostname || deviceId;
  const displayName = effectiveAlias && effectiveHostname
    ? `${effectiveAlias} (${effectiveHostname})`
    : confirmTarget;
  return { displayName, confirmTarget };
}
