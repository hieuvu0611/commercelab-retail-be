import { BadRequestException, ForbiddenException } from '@nestjs/common';
import { DatabaseService } from '../../../database/database.service';
import { ReliabilityController } from '../reliability.controller';
import { ReliabilityService, RunReport } from '../reliability.service';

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

  it('answers with the scenario list as the envelope data', async () => {
    const result = await new ReliabilityController(serviceWith().service).overview();

    expect(Array.isArray(result.data)).toBe(true);
  });

  it('accepts reports only from the runner', async () => {
    const controller = new ReliabilityController(serviceWith().service);

    await expect(controller.record({ user: { isInternal: false } }, 'run-00001', running)).rejects.toThrow(ForbiddenException);
    await expect(controller.record({ user: { isInternal: true } }, 'run-00001', running)).resolves.toMatchObject({ data: { runId: 'run-00001' } });
  });
});
