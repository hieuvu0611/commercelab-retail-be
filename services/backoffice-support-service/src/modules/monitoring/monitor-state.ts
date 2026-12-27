import { IncidentLog } from './incident-log';
import { DEFAULT_TIMINGS, ServiceTarget } from './monitor-config';
import { Scrape } from './metrics-parser';
import {
  DependencySnapshot,
  LiveLimits,
  LiveSnapshot,
  SeriesPoint,
  ServiceSnapshot,
  Status,
} from './monitoring.types';
import { TrafficRates, TrafficWindow, WINDOW_MS, combinedRates } from './traffic-window';

interface Health {
  status: Status;
  since: number;
}

interface InstanceState {
  traffic: TrafficWindow;
  scrape: Scrape | null;
  startTimeSeconds: number | null;
  replacesLostInstance: boolean;
}

interface ServiceState extends Health {
  expectedInstances: number;
  readyInstances: number | null;
  wasComplete: boolean;
  instances: Map<string, InstanceState>;
}

const SERIES_TARGET = 'api-gateway';
const MAX_SERIES_POINTS = 180;
const LIMITS: LiveLimits = {
  errorRatePct: 5,
  p95Ms: 500,
  outboxOldestSeconds: 30,
  minRequests: 10,
  windowSeconds: WINDOW_MS / 1000,
};

const replicaTarget = (id: string) => `${id} replica`;

const highest = (values: Array<number | null | undefined>): number | null => {
  const known = values.filter((value): value is number => typeof value === 'number');
  return known.length > 0 ? Math.max(...known) : null;
};

const iso = (at: number) => new Date(at).toISOString();

export class MonitorState {
  private readonly services: Map<string, ServiceState>;
  private readonly dependencies: Map<string, Health>;
  private readonly incidents = new IncidentLog();
  private series: SeriesPoint[] = [];

  constructor(services: Array<Pick<ServiceTarget, 'id' | 'expectedInstances'>>, dependencyIds: string[], startedAt: number) {
    const unknown = (): Health => ({ status: 'UNKNOWN', since: startedAt });
    this.services = new Map(
      services.map(({ id, expectedInstances }) => [
        id,
        { ...unknown(), expectedInstances, readyInstances: null, wasComplete: false, instances: new Map() },
      ]),
    );
    this.dependencies = new Map(dependencyIds.map((id) => [id, unknown()]));
  }

  expectedInstances(id: string): number {
    return this.services.get(id)?.expectedInstances ?? 1;
  }

  setReadyInstances(id: string, ready: number, at: number): void {
    const service = this.services.get(id);
    if (!service) return;
    service.readyInstances = ready;
    this.setStatus(id, ready > 0 ? 'UP' : 'DOWN', at);
    this.incidents.setActive('DOWN', replicaTarget(id), ready > 0 && ready < service.expectedInstances, at);
  }

  setStatus(id: string, status: Status, at: number): void {
    const target = this.services.get(id) ?? this.dependencies.get(id);
    if (!target || target.status === status) return;
    target.status = status;
    target.since = at;
    this.incidents.setActive('DOWN', id, status === 'DOWN', at);
  }

  applyScrapes(id: string, scrapes: Map<string, Scrape | null>, at: number): void {
    const service = this.services.get(id);
    if (!service) return;
    this.trackInstances(service, [...scrapes.keys()]);
    for (const [address, scrape] of scrapes) {
      const instance = service.instances.get(address);
      if (!instance) continue;
      instance.scrape = scrape;
      if (!scrape) continue;
      this.detectRestart(id, instance, scrape, at);
      instance.traffic.observe(scrape, at);
    }
    const answered = [...scrapes.values()].some((scrape) => scrape !== null);
    const rates = answered ? this.ratesOf(service, at) : null;
    if (rates) {
      this.judgeTraffic(id, rates, at);
      this.judgeBacklog(id, this.gauge(service, 'outboxOldestSeconds'), at);
    }
    if (id === SERIES_TARGET) this.addPoint(rates, at);
  }

  snapshot(now: number): LiveSnapshot {
    return {
      generatedAt: iso(now),
      intervalSeconds: DEFAULT_TIMINGS.intervalMs / 1000,
      limits: LIMITS,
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
    const isVisible = service.status !== 'DOWN' && [...service.instances.values()].some(({ scrape }) => scrape !== null);
    const rates = isVisible ? this.ratesOf(service, now) : null;
    return {
      id,
      status: service.status,
      since: iso(service.since),
      instancesReady: service.readyInstances,
      instancesExpected: service.expectedInstances,
      windowRequests: rates?.count ?? null,
      rps: rates?.rps ?? null,
      errorRatePct: rates?.errorRatePct ?? null,
      p95Ms: rates?.p95Ms ?? null,
      outboxPending: isVisible ? this.gauge(service, 'outboxPending') : null,
      outboxOldestSeconds: isVisible ? this.gauge(service, 'outboxOldestSeconds') : null,
    };
  }

  private ratesOf(service: ServiceState, at: number): TrafficRates {
    return combinedRates([...service.instances.values()].map(({ traffic }) => traffic), at);
  }

  private gauge(service: ServiceState, name: 'outboxPending' | 'outboxOldestSeconds'): number | null {
    return highest([...service.instances.values()].map(({ scrape }) => scrape?.[name]));
  }

  private trackInstances(service: ServiceState, addresses: string[]): void {
    const isShort = service.wasComplete && service.instances.size < service.expectedInstances;
    service.instances = new Map(
      addresses.map((address) => [
        address,
        service.instances.get(address) ?? {
          traffic: new TrafficWindow(),
          scrape: null,
          startTimeSeconds: null,
          replacesLostInstance: isShort,
        },
      ]),
    );
    service.wasComplete ||= addresses.length >= service.expectedInstances;
  }

  private detectRestart(id: string, instance: InstanceState, scrape: Scrape, at: number): void {
    const started = scrape.startTimeSeconds;
    if (started === null || started === instance.startTimeSeconds) return;
    if (instance.startTimeSeconds !== null || instance.replacesLostInstance) {
      this.incidents.recordPoint('RESTART', id, Math.min(Math.round(started * 1000), at), at);
    }
    instance.startTimeSeconds = started;
  }

  private judgeTraffic(id: string, rates: TrafficRates, at: number): void {
    const judged = rates.count >= LIMITS.minRequests;
    this.incidents.setActive('ERRORS', id, judged && (rates.errorRatePct ?? 0) > LIMITS.errorRatePct, at);
    this.incidents.setActive('SLOW', id, judged && (rates.p95Ms ?? 0) > LIMITS.p95Ms, at);
  }

  private judgeBacklog(id: string, oldestSeconds: number | null, at: number): void {
    if (oldestSeconds === null) return;
    this.incidents.setActive('BACKLOG', id, oldestSeconds > LIMITS.outboxOldestSeconds, at);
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
