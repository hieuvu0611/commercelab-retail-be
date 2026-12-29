import { readFileSync, readdirSync } from 'node:fs';
import { join } from 'node:path';
import { BadRequestException, ConflictException, ForbiddenException } from '@nestjs/common';
import { DatabaseService } from '../../../database/database.service';
import { FaultControlService } from '../fault-control.service';
import { ReliabilityController } from '../reliability.controller';
import { ReliabilityService, RunReport } from '../reliability.service';
import { RELIABILITY_SCENARIOS } from '../scenarios';

const RUNNER_DIR = join(__dirname, '../../../../../../benchmarks');

const running: RunReport = { scenarioId: 'spike', status: 'RUNNING', progress: 10, target: 'http://lab' };

function serviceWith(rows: unknown[] = []) {
  const query = jest.fn().mockResolvedValue({ rows });
  return { query, service: new ReliabilityService({ query } as unknown as DatabaseService) };
}

describe('reliability runs', () => {
  it('refuses a pass without passing checks', async () => {
    const { service, query } = serviceWith();
    const failedCheck = { name: 'errors', expected: '0', actual: '3', passed: false };

    await expect(service.record('run-00001', { ...running, status: 'PASSED' })).rejects.toThrow(BadRequestException);
    await expect(service.record('run-00001', { ...running, status: 'PASSED', checks: [failedCheck] })).rejects.toThrow(BadRequestException);
    expect(query).not.toHaveBeenCalled();
  });

  it('lists every scenario and marks a silent running one as interrupted', async () => {
    const now = Date.parse('2026-12-23T10:10:00Z');
    const { service } = serviceWith([
      { run_id: 'run-00001', scenario_id: 'spike', status: 'RUNNING', progress: 40, target: 'http://lab', metrics: {}, checks: [], started_at: '2026-12-23T10:00:00Z', updated_at: '2026-12-23T10:01:00Z' },
    ]);

    const overview = await service.overview(now);

    expect(overview.find((s) => s.id === 'spike')?.runs[0].status).toBe('ERROR');
    expect(overview.find((s) => s.id === 'soak')?.runs).toEqual([]);
  });

  it('names only criteria that the runner measures', () => {
    const runner = readdirSync(RUNNER_DIR)
      .filter((file) => /^reliability.*\.py$/.test(file))
      .map((file) => readFileSync(join(RUNNER_DIR, file), 'utf8'))
      .join('\n');
    const names = RELIABILITY_SCENARIOS.flatMap((scenario) => scenario.checks.map((check) => check.name));

    expect(names.length).toBeGreaterThan(0);
    expect(names.filter((name) => !runner.includes(`check("${name}"`))).toEqual([]);
  });

  it('names at least one criterion for every scenario', () => {
    expect(RELIABILITY_SCENARIOS.filter((scenario) => scenario.checks.length === 0)).toEqual([]);
  });

  it('answers with the scenario list as the envelope data', async () => {
    const result = await new ReliabilityController(serviceWith().service, new FaultControlService()).overview();

    expect(Array.isArray(result.data)).toBe(true);
  });

  it('accepts reports only from the runner', async () => {
    const controller = new ReliabilityController(serviceWith().service, new FaultControlService());

    await expect(controller.record({ user: { isInternal: false } }, 'run-00001', running)).rejects.toThrow(ForbiddenException);
    await expect(controller.record({ user: { isInternal: true } }, 'run-00001', running)).resolves.toMatchObject({ data: { runId: 'run-00001' } });
  });

  describe('runs started from the page', () => {
    afterEach(() => delete process.env.RELIABILITY_RUNS_ENABLED);

    function serviceAnswering(...answers: unknown[][]) {
      const query = jest.fn();
      answers.forEach((rows) => query.mockResolvedValueOnce({ rows }));
      return { query, service: new ReliabilityService({ query } as unknown as DatabaseService) };
    }

    it('refuses to queue unless the flag is on', async () => {
      const { service, query } = serviceAnswering();

      await expect(service.request('spike')).rejects.toThrow(ForbiddenException);
      expect(query).not.toHaveBeenCalled();
    });

    it('queues one run and refuses a second while one is active', async () => {
      process.env.RELIABILITY_RUNS_ENABLED = 'true';

      await expect(serviceAnswering([], [], [{ run_id: 'x' }]).service.request('spike')).resolves.toMatchObject({ runId: expect.stringContaining('spike-') });
      await expect(serviceAnswering([], [], []).service.request('spike')).rejects.toThrow(ConflictException);
    });

    it('refuses a scenario the connected runner cannot run', async () => {
      process.env.RELIABILITY_RUNS_ENABLED = 'true';
      const { service } = serviceAnswering([{ capabilities: ['spike'], last_seen_at: new Date() }]);

      await expect(service.request('zero-downtime-deploy')).rejects.toThrow(BadRequestException);
    });

    it('reports a runner as offline once it stops checking in', async () => {
      const { service } = serviceAnswering([{ capabilities: ['spike'], last_seen_at: '2026-12-23T10:00:00Z' }]);

      await expect(service.runner(Date.parse('2026-12-23T10:01:00Z'))).resolves.toEqual({ enabled: false, online: false, capabilities: [] });
    });

    it('hands the queued run to the runner only', async () => {
      process.env.RELIABILITY_RUNS_ENABLED = 'true';
      const { service } = serviceAnswering([], [{ run_id: 'spike-1', scenario_id: 'spike' }]);
      const controller = new ReliabilityController(service, new FaultControlService());
      const heartbeat = { target: 'http://lab', capabilities: ['spike'] };

      await expect(controller.claim({ user: { isInternal: false } }, heartbeat)).rejects.toThrow(ForbiddenException);
      await expect(controller.claim({ user: { isInternal: true } }, heartbeat)).resolves.toMatchObject({ data: { run: { runId: 'spike-1', scenarioId: 'spike' } } });
    });
  });
});
