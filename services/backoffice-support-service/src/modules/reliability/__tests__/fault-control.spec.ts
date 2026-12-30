import { BadRequestException, ForbiddenException } from '@nestjs/common';
import * as probes from '../../monitoring/probes';
import { FaultControlService } from '../fault-control.service';
import { resolveParameters } from '../parameters';
import { ReliabilityController } from '../reliability.controller';
import { ReliabilityService } from '../reliability.service';

describe('run parameters', () => {
  it('fills the defaults of a scenario', () => {
    expect(resolveParameters('cpu-saturation')).toEqual({
      rps: 20,
      durationSeconds: 20,
      cpuWorkers: 4,
      services: ['catalog-pricing-service'],
    });
  });

  it('keeps several chosen services once each', () => {
    const chosen = ['payment-service', 'api-gateway', 'payment-service'];

    expect(resolveParameters('memory-exhaustion', { services: chosen }).services).toEqual(['payment-service', 'api-gateway']);
  });

  it.each([
    ['cpu-saturation', { cpuWorkers: 9 }],
    ['cpu-saturation', { services: [] }],
    ['cpu-saturation', { services: ['postgres'] }],
    ['spike', { rps: 1.5 }],
    ['spike', { services: ['api-gateway'] }],
    ['forged-tokens', { rps: 5 }],
    ['workload-image-burst', { services: ['api-gateway'] }],
    ['workload-queue-backpressure', { services: ['api-gateway'] }],
  ])('refuses %s with %j', (scenarioId, params) => {
    expect(() => resolveParameters(scenarioId, params)).toThrow(BadRequestException);
  });

  it('fills defaults for workload-lab scenarios', () => {
    expect(resolveParameters('workload-image-burst')).toEqual({ rps: 20, durationSeconds: 20 });
    expect(resolveParameters('workload-queue-backpressure')).toEqual({ rps: 20, durationSeconds: 20 });
  });

  it('takes no parameters for other scenarios', () => {
    expect(resolveParameters('forged-tokens')).toEqual({});
  });
});

describe('fault control', () => {
  const answered = (status: number, body: object = {}) => ({ status, ok: status < 300, json: async () => body }) as Response;
  let fetchMock: jest.SpyInstance;

  beforeEach(() => {
    process.env.APP_ENV = 'dev';
    process.env.ORDER_SERVICE_URL = 'http://orders:8083';
    jest.spyOn(probes, 'resolveAddresses').mockResolvedValue(['10.0.0.1', '10.0.0.2']);
    fetchMock = jest.spyOn(global, 'fetch').mockResolvedValue(answered(202));
  });

  afterEach(() => {
    jest.restoreAllMocks();
    delete process.env.APP_ENV;
    delete process.env.ORDER_SERVICE_URL;
    delete process.env.RELIABILITY_RUNS_ENABLED;
  });

  const command = { service: 'order-checkout-service', kind: 'cpu', magnitude: 4, durationSeconds: 20 };

  it('reaches every replica of the service', async () => {
    const result = await new FaultControlService().apply(command);

    expect(result.instances).toEqual(['10.0.0.1', '10.0.0.2']);
    expect(fetchMock.mock.calls.map(([url]) => url)).toEqual([
      'http://10.0.0.1:8083/internal/faults',
      'http://10.0.0.2:8083/internal/faults',
    ]);
  });

  it('can address a single replica', async () => {
    await new FaultControlService().apply({ ...command, kind: 'crash', instance: '10.0.0.2' });

    expect(fetchMock).toHaveBeenCalledTimes(1);
  });

  it('refuses a service outside the list', async () => {
    await expect(new FaultControlService().apply({ ...command, service: 'postgres' })).rejects.toThrow(BadRequestException);
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it('says when a service has fault injection off', async () => {
    fetchMock.mockResolvedValue(answered(404));

    await expect(new FaultControlService().apply(command)).rejects.toThrow(ForbiddenException);
  });

  it('is open only to the runner while runs are enabled', async () => {
    const controller = new ReliabilityController(new ReliabilityService({} as never), new FaultControlService());

    process.env.RELIABILITY_RUNS_ENABLED = 'true';
    await expect(controller.injectFault({ user: { isInternal: false } }, command)).rejects.toThrow(ForbiddenException);
    delete process.env.RELIABILITY_RUNS_ENABLED;
    await expect(controller.injectFault({ user: { isInternal: true } }, command)).rejects.toThrow(ForbiddenException);
    expect(fetchMock).not.toHaveBeenCalled();
  });
});
