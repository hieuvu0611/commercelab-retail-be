export const MONITOR_CONFIG = 'MONITOR_CONFIG';

export interface ServiceTarget {
  id: string;
  url: string | null;
  expectedInstances: number;
}

export interface DependencyTarget {
  id: string;
  host: string;
  port: number;
}

export interface MonitorTimings {
  intervalMs: number;
  confirmDelayMs: number;
  healthTimeoutMs: number;
  metricsTimeoutMs: number;
  tcpTimeoutMs: number;
}

export interface MonitorConfig {
  services: ServiceTarget[];
  dependencies: DependencyTarget[];
  timings: MonitorTimings;
}

export const DEFAULT_TIMINGS: MonitorTimings = {
  intervalMs: 1000,
  confirmDelayMs: 300,
  healthTimeoutMs: 2000,
  metricsTimeoutMs: 4000,
  tcpTimeoutMs: 1000,
};

const SERVICE_URL_VARIABLES: ReadonlyArray<readonly [string, string]> = [
  ['api-gateway', 'API_GATEWAY_URL'],
  ['iam-auth-service', 'IAM_SERVICE_URL'],
  ['catalog-pricing-service', 'CATALOG_SERVICE_URL'],
  ['inventory-warehouse-service', 'INVENTORY_SERVICE_URL'],
  ['order-checkout-service', 'ORDER_SERVICE_URL'],
  ['payment-service', 'PAYMENT_SERVICE_URL'],
  ['fulfillment-shipping-service', 'FULFILLMENT_SERVICE_URL'],
  ['ledger-reconciliation-service', 'LEDGER_SERVICE_URL'],
  ['notification-service', 'NOTIFICATION_SERVICE_URL'],
];

const DEFAULT_DEPENDENCIES: ReadonlyArray<DependencyTarget> = [
  { id: 'postgres', host: 'postgres', port: 5432 },
  { id: 'redis', host: 'redis', port: 6379 },
  { id: 'mongodb', host: 'mongodb', port: 27017 },
  { id: 'redpanda', host: 'redpanda', port: 9092 },
  { id: 'opensearch', host: 'opensearch', port: 9200 },
  { id: 'clickhouse', host: 'clickhouse', port: 8123 },
  { id: 'object-storage', host: 'object-storage', port: 9000 },
];

const DEPENDENCY_ENTRY = /^([a-z-]+)=([^:=\s]+):(\d+)$/;
const MAX_PORT = 65535;

function dependencyOverrides(raw: string): Map<string, DependencyTarget> {
  const overrides = new Map<string, DependencyTarget>();
  for (const entry of raw.split(',')) {
    const match = DEPENDENCY_ENTRY.exec(entry.trim());
    if (!match) continue;
    const [, id, host, port] = match;
    if (Number(port) >= 1 && Number(port) <= MAX_PORT) {
      overrides.set(id, { id, host, port: Number(port) });
    }
  }
  return overrides;
}

const EXPECTED_ENTRY = /^([a-z-]+)=([1-9]\d*)$/;

function expectedInstances(raw: string): Map<string, number> {
  const known = new Set(SERVICE_URL_VARIABLES.map(([id]) => id));
  const expected = new Map<string, number>();
  for (const entry of raw.split(',').map((part) => part.trim()).filter(Boolean)) {
    const match = EXPECTED_ENTRY.exec(entry);
    if (!match || !known.has(match[1])) {
      throw new Error(`MONITOR_EXPECTED_INSTANCES entry "${entry}" must look like api-gateway=2`);
    }
    expected.set(match[1], Number(match[2]));
  }
  return expected;
}

export function readMonitorConfig(env: NodeJS.ProcessEnv): MonitorConfig {
  const overrides = dependencyOverrides(env.MONITOR_DEPENDENCIES ?? '');
  const expected = expectedInstances(env.MONITOR_EXPECTED_INSTANCES ?? '');
  return {
    services: SERVICE_URL_VARIABLES.map(([id, variable]) => ({
      id,
      url: env[variable]?.trim().replace(/\/+$/, '') || null,
      expectedInstances: expected.get(id) ?? 1,
    })),
    dependencies: DEFAULT_DEPENDENCIES.map((dependency) => overrides.get(dependency.id) ?? dependency),
    timings: DEFAULT_TIMINGS,
  };
}
