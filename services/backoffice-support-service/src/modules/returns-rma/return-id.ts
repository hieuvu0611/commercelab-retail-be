import { createHash } from 'crypto';

export function returnIdFor(
  caller: { isInternal?: boolean } | undefined,
  customerId: string,
  requestedId?: string,
  idempotencyKey?: string,
): string | undefined {
  if (caller?.isInternal && requestedId) return requestedId;
  if (!idempotencyKey) return undefined;
  const digest = createHash('sha256').update(`${customerId}:${idempotencyKey}`).digest('hex');
  return `RET-${digest.slice(0, 24)}`;
}
