export type ScenarioCategory = 'LOAD' | 'CONSISTENCY' | 'RESILIENCE' | 'DEPLOYMENT';

export interface ReliabilityScenario {
  id: string;
  category: ScenarioCategory;
  critical: boolean;
}

export const RELIABILITY_SCENARIOS: readonly ReliabilityScenario[] = [
  { id: 'step-load', category: 'LOAD', critical: true },
  { id: 'spike', category: 'LOAD', critical: true },
  { id: 'soak', category: 'LOAD', critical: false },
  { id: 'breakpoint', category: 'LOAD', critical: false },
  { id: 'last-item-contention', category: 'CONSISTENCY', critical: true },
  { id: 'duplicate-checkout', category: 'CONSISTENCY', critical: true },
  { id: 'duplicate-webhook', category: 'CONSISTENCY', critical: true },
  { id: 'zero-downtime-deploy', category: 'DEPLOYMENT', critical: true },
  { id: 'service-kill', category: 'RESILIENCE', critical: true },
  { id: 'database-outage', category: 'RESILIENCE', critical: true },
  { id: 'redis-outage', category: 'RESILIENCE', critical: false },
  { id: 'broker-outage', category: 'RESILIENCE', critical: false },
];
