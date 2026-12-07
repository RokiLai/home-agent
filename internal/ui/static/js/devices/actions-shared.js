import { createIdempotencyKey } from '../idempotency.mjs';

export function commandHeaders(idempotencyKey = createIdempotencyKey()) {
  return { 'Content-Type': 'application/json', 'Idempotency-Key': idempotencyKey };
}
