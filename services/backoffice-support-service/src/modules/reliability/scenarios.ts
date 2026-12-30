export type ScenarioCategory = 'LOAD' | 'CONSISTENCY' | 'RESOURCE' | 'DEPLOYMENT' | 'RESILIENCE' | 'DATA' | 'SECURITY';

export interface ScenarioCheck {
  name: string;
  expected: string;
}

export interface ReliabilityScenario {
  id: string;
  category: ScenarioCategory;
  critical: boolean;
  requiresKubernetes?: boolean;
  checks: readonly ScenarioCheck[];
}

const criterion = (name: string, expected: string): ScenarioCheck => ({ name, expected });

const ERROR_RATE = criterion('errorRate', '<= 1.0%');
const TRAFFIC = [ERROR_RATE, criterion('p95Latency', '<= 500 ms')];
const NO_SERVER_ERRORS = criterion('noServerErrors', '0');
const SAME_PROCESS = criterion('noRestart', 'same process');
const RECOVERS = criterion('recovers', '<= 60 s');
const HEALTHY = criterion('healthyAfterwards', '0 failed');
const RECOVERY = [RECOVERS, HEALTHY];
const STRESSED = criterion('targetsStressed', 'every chosen instance');
const BROWSING = criterion('browsingUnaffected', '0 failed');
const READS_UNAVAILABLE = criterion('readsAnswer503', '503 DEPENDENCY_UNAVAILABLE');
const CHECKOUT = [criterion('checkoutRefused', '503 DEPENDENCY_UNAVAILABLE'), criterion('checkoutRecovers', '201')];

export const RELIABILITY_SCENARIOS: readonly ReliabilityScenario[] = [
  { id: 'step-load', category: 'LOAD', critical: true, checks: TRAFFIC },
  { id: 'spike', category: 'LOAD', critical: true, checks: TRAFFIC },
  { id: 'soak', category: 'LOAD', critical: false, checks: TRAFFIC },
  {
    id: 'breakpoint', category: 'LOAD', critical: false,
    checks: [criterion('sustainedRps', 'at least the base rate')],
  },
  {
    id: 'last-item-contention', category: 'CONSISTENCY', critical: true,
    checks: [criterion('noOversell', 'exactly the available stock'), NO_SERVER_ERRORS],
  },
  {
    id: 'duplicate-checkout', category: 'CONSISTENCY', critical: true,
    checks: [criterion('oneOrder', '1 order'), NO_SERVER_ERRORS],
  },
  {
    id: 'duplicate-webhook', category: 'CONSISTENCY', critical: true,
    checks: [criterion('capturedOnce', 'exactly the order total'), criterion('allAcknowledged', '0 rejected')],
  },
  { id: 'memory-pressure', category: 'RESOURCE', critical: true, checks: [STRESSED, ...TRAFFIC, SAME_PROCESS, HEALTHY] },
  {
    id: 'memory-exhaustion', category: 'RESOURCE', critical: true,
    checks: [criterion('killedAndRestarted', 'new process'), ...RECOVERY],
  },
  { id: 'cpu-saturation', category: 'RESOURCE', critical: true, checks: [STRESSED, ...TRAFFIC, SAME_PROCESS, HEALTHY] },
  {
    id: 'zero-downtime-deploy', category: 'DEPLOYMENT', critical: true, requiresKubernetes: true,
    checks: [criterion('zeroFailedRequests', '0 failed')],
  },
  {
    id: 'redeploy-under-pressure', category: 'DEPLOYMENT', critical: true,
    checks: [criterion('downtime', '<= 30 s'), ...RECOVERY],
  },
  {
    id: 'graceful-shutdown', category: 'DEPLOYMENT', critical: true,
    checks: [criterion('inFlightCompleted', '10 of 10'), RECOVERS],
  },
  { id: 'cold-start', category: 'DEPLOYMENT', critical: false, checks: [criterion('recovers', '<= 30 s'), HEALTHY] },
  {
    id: 'migration-rerun', category: 'DEPLOYMENT', critical: true,
    checks: [criterion('migrationsRerun', 'exit 0'), ...TRAFFIC],
  },
  { id: 'bad-release-rollback', category: 'DEPLOYMENT', critical: true, requiresKubernetes: true, checks: RECOVERY },
  {
    id: 'hpa-scale-out', category: 'DEPLOYMENT', critical: true, requiresKubernetes: true,
    checks: [criterion('scaledOut', 'more ready replicas than before'), ERROR_RATE],
  },
  {
    id: 'node-drain', category: 'DEPLOYMENT', critical: false, requiresKubernetes: true,
    checks: [criterion('drainCompletes', 'exit 0'), criterion('podsRescheduled', '2 ready replicas of each within 180 s'), ERROR_RATE],
  },
  {
    id: 'service-kill', category: 'RESILIENCE', critical: true,
    checks: [criterion('processRestarted', 'new process'), ...RECOVERY],
  },
  {
    id: 'process-crash-loop', category: 'RESILIENCE', critical: true,
    checks: [criterion('restartsEveryTime', '3 restarts'), ...RECOVERY],
  },
  { id: 'database-outage', category: 'RESILIENCE', critical: true, checks: [READS_UNAVAILABLE, ...RECOVERY] },
  {
    id: 'redis-outage', category: 'RESILIENCE', critical: false,
    checks: [criterion('signInFailsClosed', '503'), criterion('cartFailsClosed', '503'), BROWSING, ...RECOVERY],
  },
  {
    id: 'broker-outage', category: 'RESILIENCE', critical: false,
    checks: [criterion('checkoutAccepted', '201'), criterion('backlogGrows', 'more than before'), criterion('backlogDrains', '0 rows within 60 s'), ...RECOVERY],
  },
  { id: 'mongo-outage', category: 'RESILIENCE', critical: false, checks: [READS_UNAVAILABLE, ...RECOVERY] },
  {
    id: 'search-outage', category: 'RESILIENCE', critical: false,
    checks: [criterion('searchFallsBack', '200 served by mongodb'), BROWSING, criterion('searchReturns', '200 served by opensearch'), ...RECOVERY],
  },
  { id: 'payment-outage', category: 'RESILIENCE', critical: true, checks: [BROWSING, ...CHECKOUT, ...RECOVERY] },
  {
    id: 'inventory-outage', category: 'RESILIENCE', critical: true,
    checks: [criterion('readsReportUnknownStock', '200 with availability unknown'), ...CHECKOUT, ...RECOVERY],
  },
  {
    id: 'slow-dependency', category: 'RESILIENCE', critical: true,
    checks: [criterion('otherServiceStaysFast', '0 failed, p95 <= 500 ms'), HEALTHY],
  },
  {
    id: 'error-burst', category: 'RESILIENCE', critical: false,
    checks: [criterion('faultReachedTraffic', '> 0 failed'), ...RECOVERY],
  },
  {
    id: 'backup-restore', category: 'DATA', critical: true,
    checks: [criterion('rowCountsMatch', 'every table identical')],
  },
  {
    id: 'forged-webhook', category: 'SECURITY', critical: true,
    checks: [criterion('forgeryRejected', '401 INVALID_SIGNATURE for every delivery'), NO_SERVER_ERRORS],
  },
  {
    id: 'forged-tokens', category: 'SECURITY', critical: true,
    checks: [criterion('allRefused', '20 refused'), NO_SERVER_ERRORS],
  },
  { id: 'oversized-body', category: 'SECURITY', critical: false, checks: [criterion('rejected', '413'), HEALTHY] },
  {
    id: 'slow-clients', category: 'SECURITY', critical: true,
    checks: [...TRAFFIC, criterion('stalledConnectionsClosed', '100 within 15 s')],
  },
  {
    id: 'workload-image-burst', category: 'RESOURCE', critical: false,
    checks: [criterion('workloadCompleted', '> 0 jobs'), NO_SERVER_ERRORS, ...TRAFFIC, HEALTHY],
  },
  {
    id: 'workload-queue-backpressure', category: 'RESILIENCE', critical: true,
    checks: [
      criterion('backpressureTriggered', '> 0 x 503'),
      NO_SERVER_ERRORS,
      criterion('queueDrains', '0 active/queued within 60 s'),
      ...TRAFFIC,
    ],
  },
];
