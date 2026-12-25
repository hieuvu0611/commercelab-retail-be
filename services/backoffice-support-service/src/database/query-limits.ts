const UNIT_MS: Record<string, number> = { ms: 1, s: 1000, m: 60000 };

const DATABASE_TIME_LIMIT_CODES = new Set(['57014', '55P03']);

function limitFromEnv(name: string, fallbackMs: number): number {
  const value = process.env[name];
  if (!value) return fallbackMs;
  const [, amount, unit] = /^(\d+)(ms|s|m)$/.exec(value) ?? [];
  const milliseconds = Number(amount) * UNIT_MS[unit];
  if (!(milliseconds > 0)) {
    throw new Error(`${name} must be a positive duration such as 15s, 500ms or 1m`);
  }
  return milliseconds;
}

export function queryLimits(): { statement_timeout: number; lock_timeout: number } {
  return {
    statement_timeout: limitFromEnv('DB_STATEMENT_TIMEOUT', 15000),
    lock_timeout: limitFromEnv('DB_LOCK_TIMEOUT', 2000),
  };
}

export function isDatabaseTimeLimitError(error: unknown): boolean {
  return DATABASE_TIME_LIMIT_CODES.has((error as { code?: string } | null)?.code ?? '');
}
