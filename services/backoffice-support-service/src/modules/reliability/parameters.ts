import { BadRequestException } from '@nestjs/common';

export const FAULT_SERVICES = [
  'api-gateway',
  'iam-auth-service',
  'catalog-pricing-service',
  'inventory-warehouse-service',
  'order-checkout-service',
  'payment-service',
  'fulfillment-shipping-service',
  'ledger-reconciliation-service',
  'notification-service',
] as const;

export type NumberParameterName =
  | 'rps'
  | 'durationSeconds'
  | 'cpuWorkers'
  | 'memoryPercent'
  | 'delayMs'
  | 'errorPercent';

export interface NumberParameter {
  name: NumberParameterName;
  min: number;
  max: number;
  default: number;
}

export interface ScenarioParameters {
  services?: { options: readonly string[]; defaults: readonly string[] };
  numbers: readonly NumberParameter[];
}

export type RunParameters = Partial<Record<NumberParameterName, number>> & { services?: string[] };

const numberParameter = (name: NumberParameterName, min: number, max: number, value: number): NumberParameter => ({
  name,
  min,
  max,
  default: value,
});

const rps = numberParameter('rps', 1, 200, 20);
const services = { options: FAULT_SERVICES, defaults: ['catalog-pricing-service'] };
const faultSeconds = numberParameter('durationSeconds', 10, 60, 20);

export const SCENARIO_PARAMETERS: Readonly<Record<string, ScenarioParameters>> = {
  'step-load': { numbers: [rps, numberParameter('durationSeconds', 30, 300, 60)] },
  spike: { numbers: [rps, numberParameter('durationSeconds', 30, 300, 45)] },
  soak: { numbers: [rps, numberParameter('durationSeconds', 60, 900, 600)] },
  breakpoint: { numbers: [rps] },
  'cpu-saturation': { services, numbers: [rps, faultSeconds, numberParameter('cpuWorkers', 1, 8, 4)] },
  'memory-pressure': { services, numbers: [rps, faultSeconds, numberParameter('memoryPercent', 30, 95, 80)] },
  'memory-exhaustion': { services, numbers: [] },
  'process-crash-loop': { services, numbers: [] },
  'service-kill': { services, numbers: [] },
  'slow-dependency': { numbers: [numberParameter('delayMs', 500, 10000, 3000)] },
  'error-burst': { numbers: [numberParameter('errorPercent', 1, 100, 50)] },
  'workload-image-burst': { numbers: [rps, faultSeconds] },
  'workload-queue-backpressure': { numbers: [rps, faultSeconds] },
};

export function resolveParameters(scenarioId: string, requested: unknown = {}): RunParameters {
  const accepted = SCENARIO_PARAMETERS[scenarioId];
  if (requested === null || typeof requested !== 'object' || Array.isArray(requested)) {
    throw new BadRequestException('params must be an object');
  }
  const given = requested as Record<string, unknown>;
  const known = new Set<string>([...(accepted?.numbers.map(({ name }) => name) ?? []), ...(accepted?.services ? ['services'] : [])]);
  const unknown = Object.keys(given).filter((name) => !known.has(name));
  if (unknown.length > 0) throw new BadRequestException(`this scenario does not take ${unknown.join(', ')}`);
  if (!accepted) return {};

  const resolved: RunParameters = {};
  for (const { name, min, max, default: fallback } of accepted.numbers) {
    const value = given[name] ?? fallback;
    if (typeof value !== 'number' || !Number.isInteger(value) || value < min || value > max) {
      throw new BadRequestException(`${name} must be a whole number from ${min} to ${max}`);
    }
    resolved[name] = value;
  }
  if (accepted.services) {
    const value = given.services ?? accepted.services.defaults;
    const { options } = accepted.services;
    if (!Array.isArray(value) || value.length === 0 || !value.every((item) => options.includes(item))) {
      throw new BadRequestException(`services must name at least one of ${options.join(', ')}`);
    }
    resolved.services = [...new Set<string>(value)];
  }
  return resolved;
}
