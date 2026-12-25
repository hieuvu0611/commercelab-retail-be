const DEFAULT_OUTBOUND_TIMEOUT_MS = 10000;

export function outboundTimeoutMs(): number {
  const value = process.env.OUTBOUND_TIMEOUT_MS;
  if (!value) return DEFAULT_OUTBOUND_TIMEOUT_MS;
  const milliseconds = Number(value);
  if (!Number.isInteger(milliseconds) || milliseconds <= 0) {
    throw new Error('OUTBOUND_TIMEOUT_MS must be a positive number of milliseconds');
  }
  return milliseconds;
}

export function outboundSignal(): AbortSignal {
  return AbortSignal.timeout(outboundTimeoutMs());
}
