export interface RequestSample {
  isError: boolean;
  value: number;
}

export interface BucketSample {
  le: number;
  value: number;
}

export interface Scrape {
  startTimeSeconds: number | null;
  outboxPending: number | null;
  outboxOldestSeconds: number | null;
  requests: Map<string, RequestSample>;
  buckets: Map<string, BucketSample>;
}

type Labels = Record<string, string>;

const SAMPLE_LINE = /^([a-zA-Z_:][a-zA-Z0-9_:]*)(?:\{(.*)\})?\s+(\S+)/;
const LABEL = /([a-zA-Z_][a-zA-Z0-9_]*)="((?:\\.|[^"\\])*)"/g;
const IGNORED_PATHS = new Set(['/health', '/metrics', '/api/v1/backoffice/reliability/live']);
const EVENT_STREAM_SUFFIX = '/stream';

const GAUGES: Record<string, 'startTimeSeconds' | 'outboxPending' | 'outboxOldestSeconds'> = {
  commercelab_process_start_time_seconds: 'startTimeSeconds',
  commercelab_outbox_pending_rows: 'outboxPending',
  commercelab_outbox_oldest_age_seconds: 'outboxOldestSeconds',
  commercelab_outbox_oldest_unpublished_seconds: 'outboxOldestSeconds',
};

function parseLabels(raw: string): Labels {
  return Object.fromEntries(
    Array.from(raw.matchAll(LABEL), ([, name, value]) => [name, value.replace(/\\(.)/g, '$1')]),
  );
}

function isIgnored(path: string): boolean {
  return IGNORED_PATHS.has(path) || path.endsWith(EVENT_STREAM_SUFFIX);
}

function addSample(scrape: Scrape, name: string, labels: Labels, value: number): void {
  const gauge = GAUGES[name];
  if (gauge) {
    scrape[gauge] = Math.max(scrape[gauge] ?? value, value);
    return;
  }
  const { method, path = '', status = '', le } = labels;
  if (isIgnored(path)) return;
  if (name === 'commercelab_http_requests_total') {
    scrape.requests.set(`${method} ${path} ${status}`, { isError: status.startsWith('5'), value });
  } else if (name === 'commercelab_http_request_duration_seconds_bucket') {
    const bound = le === '+Inf' ? Infinity : Number(le);
    scrape.buckets.set(`${method} ${path} ${le}`, { le: bound, value });
  }
}

export function parseMetrics(body: string): Scrape {
  const scrape: Scrape = {
    startTimeSeconds: null,
    outboxPending: null,
    outboxOldestSeconds: null,
    requests: new Map(),
    buckets: new Map(),
  };
  for (const line of body.split('\n')) {
    const match = SAMPLE_LINE.exec(line);
    if (!match) continue;
    const value = Number(match[3]);
    if (Number.isFinite(value)) {
      addSample(scrape, match[1], parseLabels(match[2] ?? ''), value);
    }
  }
  return scrape;
}
