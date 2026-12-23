import { BadRequestException, Injectable } from '@nestjs/common';
import { DatabaseService } from '../../database/database.service';
import { RELIABILITY_SCENARIOS, ReliabilityScenario } from './scenarios';

export const RUN_STATUSES = ['RUNNING', 'PASSED', 'FAILED', 'ERROR'] as const;
export type RunStatus = (typeof RUN_STATUSES)[number];

export interface RunCheck {
  name: string;
  expected: string;
  actual: string;
  passed: boolean;
}

export interface RunReport {
  scenarioId: string;
  status: RunStatus;
  progress: number;
  target: string;
  commitSha?: string;
  note?: string;
  metrics?: Record<string, number>;
  checks?: RunCheck[];
}

export interface ReliabilityRun extends RunReport {
  runId: string;
  startedAt: string;
  updatedAt: string;
}

const STALE_AFTER_MS = 2 * 60 * 1000;
const HISTORY_PER_SCENARIO = 10;
const RUN_ID_PATTERN = /^[A-Za-z0-9._-]{8,64}$/;

@Injectable()
export class ReliabilityService {
  constructor(private readonly db: DatabaseService) {}

  async overview(now = Date.now()): Promise<Array<ReliabilityScenario & { runs: ReliabilityRun[] }>> {
    const result = await this.db.query(
      `SELECT * FROM (
         SELECT *, ROW_NUMBER() OVER (PARTITION BY scenario_id ORDER BY started_at DESC) AS position
         FROM support.reliability_runs
       ) ranked WHERE position <= $1 ORDER BY started_at DESC`,
      [HISTORY_PER_SCENARIO],
    );
    const runs = result.rows.map((row) => this.toRun(row, now));
    return RELIABILITY_SCENARIOS.map((scenario) => ({
      ...scenario,
      runs: runs.filter((run) => run.scenarioId === scenario.id),
    }));
  }

  async record(runId: string, report: RunReport): Promise<void> {
    this.validate(runId, report);
    await this.db.query(
      `INSERT INTO support.reliability_runs
         (run_id, scenario_id, status, progress, target, commit_sha, note, metrics, checks)
       VALUES ($1,$2,$3,$4,$5,$6,$7,$8::jsonb,$9::jsonb)
       ON CONFLICT (run_id) DO UPDATE SET
         status = EXCLUDED.status, progress = EXCLUDED.progress, note = EXCLUDED.note,
         metrics = EXCLUDED.metrics, checks = EXCLUDED.checks, updated_at = NOW()
       WHERE support.reliability_runs.status = 'RUNNING'`,
      [
        runId,
        report.scenarioId,
        report.status,
        report.progress,
        report.target,
        report.commitSha ?? null,
        report.note ?? null,
        JSON.stringify(report.metrics ?? {}),
        JSON.stringify(report.checks ?? []),
      ],
    );
  }

  private validate(runId: string, report: RunReport): void {
    const problems: string[] = [];
    if (!RUN_ID_PATTERN.test(runId)) problems.push('runId is invalid');
    if (!RELIABILITY_SCENARIOS.some((scenario) => scenario.id === report?.scenarioId)) problems.push('unknown scenarioId');
    if (!RUN_STATUSES.includes(report?.status)) problems.push('unknown status');
    if (!Number.isInteger(report?.progress) || report.progress < 0 || report.progress > 100) problems.push('progress must be 0 to 100');
    if (typeof report?.target !== 'string' || !report.target || report.target.length > 255) problems.push('target is required');
    const checks = report?.checks ?? [];
    if (!Array.isArray(checks)) problems.push('checks must be a list');
    else if (report?.status === 'PASSED' && (checks.length === 0 || checks.some((check) => check.passed !== true))) {
      problems.push('a passed run needs checks that all passed');
    }
    if (problems.length > 0) throw new BadRequestException(problems.join('; '));
  }

  private toRun(row: any, now: number): ReliabilityRun {
    const updatedAt = new Date(row.updated_at);
    const interrupted = row.status === 'RUNNING' && now - updatedAt.getTime() > STALE_AFTER_MS;
    return {
      runId: row.run_id,
      scenarioId: row.scenario_id,
      status: interrupted ? 'ERROR' : row.status,
      progress: row.progress,
      target: row.target,
      commitSha: row.commit_sha ?? undefined,
      note: interrupted ? 'The runner stopped reporting before the run finished' : (row.note ?? undefined),
      metrics: row.metrics,
      checks: row.checks,
      startedAt: new Date(row.started_at).toISOString(),
      updatedAt: updatedAt.toISOString(),
    };
  }
}
