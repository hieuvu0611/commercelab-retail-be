export type Status = 'UP' | 'DOWN' | 'UNKNOWN';

export type IncidentKind = 'DOWN' | 'RESTART' | 'ERRORS' | 'SLOW' | 'BACKLOG';

export interface TrafficValues {
  rps: number | null;
  errorRatePct: number | null;
  p95Ms: number | null;
}

export interface ServiceSnapshot extends TrafficValues {
  windowRequests: number | null;
  id: string;
  status: Status;
  since: string;
  instancesReady: number | null;
  instancesExpected: number;
  outboxPending: number | null;
  outboxOldestSeconds: number | null;
}

export interface DependencySnapshot {
  id: string;
  status: Status;
  since: string;
}

export interface SeriesPoint extends TrafficValues {
  at: string;
}

export interface Incident {
  id: string;
  kind: IncidentKind;
  target: string;
  startedAt: string;
  resolvedAt: string | null;
}

export interface LiveLimits {
  errorRatePct: number;
  p95Ms: number;
  outboxOldestSeconds: number;
  minRequests: number;
  windowSeconds: number;
}

export interface LiveSnapshot {
  generatedAt: string;
  intervalSeconds: number;
  limits: LiveLimits;
  services: ServiceSnapshot[];
  dependencies: DependencySnapshot[];
  series: SeriesPoint[];
  incidents: Incident[];
}
