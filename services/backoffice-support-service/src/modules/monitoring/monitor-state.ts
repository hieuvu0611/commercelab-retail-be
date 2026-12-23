import { IncidentLog } from './incident-log';
import { DEFAULT_TIMINGS } from './monitor-config';
import { Scrape } from './metrics-parser';
import {
  DependencySnapshot,
  LiveSnapshot,
  SeriesPoint,
  ServiceSnapshot,
  Status,
} from './monitoring.types';
import { TrafficRates, TrafficWindow } from './traffic-window';

interface Health {
  status: Status;
  since: number;
}

interface ServiceState extends Health {
  traffic: TrafficWindow;
  scrape: Scrape | null;
  startTimeSeconds: number | null;
}

const SERIES_TARGET = 'api-gateway';
const MAX_SERIES_POINTS = 180;
const MIN_REQUESTS = 10;
const MAX_ERROR_RATE_PCT = 5;
const MAX_P95_MS = 500;
const MAX_OUTBOX_AGE_SECONDS = 30;

const iso = (at: number) => new Date(at).toISOString();

export class MonitorState {
  private readonly services: Map<string, ServiceState>;
  private readonly dependencies: Map<string, Health>;
  private readonly incidents = new IncidentLog();
  private series: SeriesPoint[] = [];

  constructor(serviceIds: string[], dependencyIds: string[], startedAt: number) {
    const unknown = (): Health => ({ status: 'UNKNOWN', since: startedAt });
    this.services = new Map(
      serviceIds.map((id) => [id, { ...unknown(), traffic: new TrafficWindow(), scrape: null, startTimeSeconds: null }]),
    );
    this.dependencies = new Map(dependencyIds.map((id) => [id, unknown()]));
  }

  setStatus(id: string, status: Status, at: number): void {
    const target = this.services.get(id) ?? this.dependencies.get(id);
    if (!target || target.status === status) return;
    target.status = status;
    target.since = at;
    this.incidents.setActive('DOWN', id, status === 'DOWN', at);
  }

  applyScrape(id: string, scrape: Scrape, at: number): void {
    const service = this.services.get(id);
    if (!service) return;
    this.detectRestart(id, service, scrape, at);
    service.scrape = scrape;
    service.traffic.observe(scrape, at);
    const rates = service.traffic.rates(at);
    this.judgeTraffic(id, rates, at);
    this.judgeBacklog(id, scrape.outboxOldestSeconds, at);
    if (id === SERIES_TARGET) this.addPoint(rates, at);
  }

  failScrape(id: string, at: number): void {
    const service = this.services.get(id);
    if (!service) return;
    service.scrape = null;
    if (id === SERIES_TARGET) this.addPoint(null, at);
  }

  snapshot(now: number): LiveSnapshot {
    return {
      generatedAt: iso(now),
      intervalSeconds: DEFAULT_TIMINGS.intervalMs / 1000,
      services: [...this.services].map(([id, service]) => this.describe(id, service, now)),
      dependencies: [...this.dependencies].map(([id, health]): DependencySnapshot => ({
        id,
        status: health.status,
        since: iso(health.since),
      })),
      series: [...this.series],
      incidents: this.incidents.list(),
    };
  }

  private describe(id: string, service: ServiceState, now: number): ServiceSnapshot {
    const scrape = service.status === 'DOWN' ? null : service.scrape;
    const rates = scrape ? service.traffic.rates(now) : null;
    return {
      id,
      status: service.status,
      since: iso(service.since),
      rps: rates?.rps ?? null,
      errorRatePct: rates?.errorRatePct ?? null,
      p95Ms: rates?.p95Ms ?? null,
      outboxPending: scrape?.outboxPending ?? null,
      outboxOldestSeconds: scrape?.outboxOldestSeconds ?? null,
    };
  }

  private detectRestart(id: string, service: ServiceState, scrape: Scrape, at: number): void {
    const started = scrape.startTimeSeconds;
    if (started === null) return;
    if (service.startTimeSeconds !== null && service.startTimeSeconds !== started) {
      this.incidents.recordPoint('RESTART', id, Math.min(Math.round(started * 1000), at), at);
    }
    service.startTimeSeconds = started;
  }

  private judgeTraffic(id: string, rates: TrafficRates, at: number): void {
    const judged = rates.count >= MIN_REQUESTS;
    this.incidents.setActive('ERRORS', id, judged && (rates.errorRatePct ?? 0) > MAX_ERROR_RATE_PCT, at);
    this.incidents.setActive('SLOW', id, judged && (rates.p95Ms ?? 0) > MAX_P95_MS, at);
  }

  private judgeBacklog(id: string, oldestSeconds: number | null, at: number): void {
    if (oldestSeconds === null) return;
    this.incidents.setActive('BACKLOG', id, oldestSeconds > MAX_OUTBOX_AGE_SECONDS, at);
  }

  private addPoint(rates: TrafficRates | null, at: number): void {
    const point: SeriesPoint = {
      at: iso(at),
      rps: rates?.rps ?? null,
      errorRatePct: rates?.errorRatePct ?? null,
      p95Ms: rates?.p95Ms ?? null,
    };
    this.series = [...this.series, point].slice(-MAX_SERIES_POINTS);
  }
}
