export type ScenarioCategory = 'LOAD' | 'CONSISTENCY' | 'RESOURCE' | 'DEPLOYMENT' | 'RESILIENCE' | 'DATA' | 'SECURITY';

export interface ReliabilityScenario {
  id: string;
  category: ScenarioCategory;
  critical: boolean;
  requiresKubernetes?: boolean;
}

export const RELIABILITY_SCENARIOS: readonly ReliabilityScenario[] = [
  { id: 'step-load', category: 'LOAD', critical: true },
  { id: 'spike', category: 'LOAD', critical: true },
  { id: 'soak', category: 'LOAD', critical: false },
  { id: 'breakpoint', category: 'LOAD', critical: false },
  { id: 'last-item-contention', category: 'CONSISTENCY', critical: true },
  { id: 'duplicate-checkout', category: 'CONSISTENCY', critical: true },
  { id: 'duplicate-webhook', category: 'CONSISTENCY', critical: true },
  { id: 'memory-pressure', category: 'RESOURCE', critical: true },
  { id: 'memory-exhaustion', category: 'RESOURCE', critical: true },
  { id: 'cpu-saturation', category: 'RESOURCE', critical: true },
  { id: 'zero-downtime-deploy', category: 'DEPLOYMENT', critical: true, requiresKubernetes: true },
  { id: 'redeploy-under-pressure', category: 'DEPLOYMENT', critical: true },
  { id: 'graceful-shutdown', category: 'DEPLOYMENT', critical: true },
  { id: 'cold-start', category: 'DEPLOYMENT', critical: false },
  { id: 'migration-rerun', category: 'DEPLOYMENT', critical: true },
  { id: 'bad-release-rollback', category: 'DEPLOYMENT', critical: true, requiresKubernetes: true },
  { id: 'hpa-scale-out', category: 'DEPLOYMENT', critical: true, requiresKubernetes: true },
  { id: 'node-drain', category: 'DEPLOYMENT', critical: false, requiresKubernetes: true },
  { id: 'service-kill', category: 'RESILIENCE', critical: true },
  { id: 'process-crash-loop', category: 'RESILIENCE', critical: true },
  { id: 'database-outage', category: 'RESILIENCE', critical: true },
  { id: 'redis-outage', category: 'RESILIENCE', critical: false },
  { id: 'broker-outage', category: 'RESILIENCE', critical: false },
  { id: 'mongo-outage', category: 'RESILIENCE', critical: false },
  { id: 'search-outage', category: 'RESILIENCE', critical: false },
  { id: 'payment-outage', category: 'RESILIENCE', critical: true },
  { id: 'inventory-outage', category: 'RESILIENCE', critical: true },
  { id: 'slow-dependency', category: 'RESILIENCE', critical: true },
  { id: 'error-burst', category: 'RESILIENCE', critical: false },
  { id: 'backup-restore', category: 'DATA', critical: true },
  { id: 'forged-webhook', category: 'SECURITY', critical: true },
  { id: 'forged-tokens', category: 'SECURITY', critical: true },
  { id: 'oversized-body', category: 'SECURITY', critical: false },
  { id: 'slow-clients', category: 'SECURITY', critical: true },
];
