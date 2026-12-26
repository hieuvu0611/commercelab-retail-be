import { Scrape } from './metrics-parser';
import { TrafficValues } from './monitoring.types';

export interface TrafficRates extends TrafficValues {
  count: number;
}

interface Sample {
  at: number;
  elapsedMs: number;
  requests: number;
  errors: number;
  buckets: Map<number, number>;
}

export const WINDOW_MS = 5000;
const PERCENTILE = 0.95;
const NO_RATES: TrafficRates = { count: 0, rps: null, errorRatePct: null, p95Ms: null };

const round = (value: number) => Math.round(value * 10) / 10;

function increase(current: number, previous: number | undefined): number {
  if (previous === undefined || current < previous) return current;
  return current - previous;
}

function toSample(previous: Scrape | null, scrape: Scrape, at: number, elapsedMs: number): Sample {
  const sample: Sample = { at, elapsedMs, requests: 0, errors: 0, buckets: new Map() };
  for (const [key, { isError, value }] of scrape.requests) {
    const delta = increase(value, previous?.requests.get(key)?.value);
    sample.requests += delta;
    if (isError) sample.errors += delta;
  }
  for (const [key, { le, value }] of scrape.buckets) {
    const delta = increase(value, previous?.buckets.get(key)?.value);
    sample.buckets.set(le, (sample.buckets.get(le) ?? 0) + delta);
  }
  return sample;
}

function percentileMs(samples: Sample[]): number | null {
  const totals = new Map<number, number>();
  for (const sample of samples) {
    for (const [le, count] of sample.buckets) totals.set(le, (totals.get(le) ?? 0) + count);
  }
  const bounds = [...totals.keys()].sort((a, b) => a - b);
  const count = totals.get(Infinity) ?? 0;
  if (count === 0) return null;
  const rank = PERCENTILE * count;
  let lower = 0;
  let below = 0;
  for (const bound of bounds) {
    const cumulative = totals.get(bound) ?? 0;
    if (cumulative >= rank) {
      if (bound === Infinity) break;
      return Math.round((lower + ((bound - lower) * (rank - below)) / (cumulative - below)) * 1000);
    }
    lower = bound;
    below = cumulative;
  }
  return Math.round(lower * 1000);
}

export class TrafficWindow {
  private previous: { scrape: Scrape; at: number } | null = null;
  private samples: Sample[] = [];

  observe(scrape: Scrape, at: number): void {
    const previous = this.previous;
    this.previous = { scrape, at };
    if (!previous || at <= previous.at) return;
    const restarted = previous.scrape.startTimeSeconds !== scrape.startTimeSeconds;
    const baseline = restarted ? null : previous.scrape;
    this.samples = [...this.samples, toSample(baseline, scrape, at, at - previous.at)];
  }

  rates(now: number): TrafficRates {
    return combinedRates([this], now);
  }

  recent(now: number): Sample[] {
    this.samples = this.samples.filter((sample) => sample.at > now - WINDOW_MS);
    return this.samples;
  }
}

const total = (samples: Sample[], field: 'requests' | 'errors' | 'elapsedMs') =>
  samples.reduce((sum, sample) => sum + sample[field], 0);

export function combinedRates(windows: TrafficWindow[], now: number): TrafficRates {
  const perInstance = windows.map((window) => window.recent(now)).filter((samples) => samples.length > 0);
  if (perInstance.length === 0) return NO_RATES;
  const samples = perInstance.flat();
  const count = total(samples, 'requests');
  const requestsPerSecond = perInstance.reduce(
    (sum, own) => sum + (total(own, 'requests') * 1000) / total(own, 'elapsedMs'),
    0,
  );
  return {
    count,
    rps: round(requestsPerSecond),
    errorRatePct: count > 0 ? round((total(samples, 'errors') * 100) / count) : null,
    p95Ms: percentileMs(samples),
  };
}
