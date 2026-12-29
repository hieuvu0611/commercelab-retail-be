import { BadRequestException, ConflictException, ForbiddenException, Injectable } from '@nestjs/common';
import { randomUUID } from 'node:crypto';
import { DatabaseService } from '../../database/database.service';
import { resolveParameters, RunParameters, SCENARIO_PARAMETERS, ScenarioParameters } from './parameters';
import { RELIABILITY_SCENARIOS, ReliabilityScenario } from './scenarios';

export const RUN_STATUSES = ['RUNNING', 'PASSED', 'FAILED', 'ERROR'] as const;
export type RunStatus = (typeof RUN_STATUSES)[number];
export type StoredRunStatus = RunStatus | 'QUEUED';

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

export interface ReliabilityRun extends Omit<RunReport, 'status'> {
  status: StoredRunStatus;
  runId: string;
  params: RunParameters;
  startedAt: string;
  updatedAt: string;
}

export interface RunnerHeartbeat {
  target: string;
  commitSha?: string;
  capabilities: string[];
  busy?: boolean;
}

export interface RunnerState {
  enabled: boolean;
  online: boolean;
  capabilities: string[];
}

export interface ClaimedRun {
  runId: string;
  scenarioId: string;
  params: RunParameters;
}

const STALE_AFTER_MS = 2 * 60 * 1000;
const QUEUE_EXPIRY_MS = 10 * 60 * 1000;
const RUNNER_SILENT_AFTER_MS = 15 * 1000;
const RUNNER_KEY = 'default';
const NOT_CLAIMED_NOTE = 'No runner picked up this run';
const HISTORY_PER_SCENARIO = 10;
const RUN_ID_PATTERN = /^[A-Za-z0-9._-]{8,64}$/;

@Injectable()
export class ReliabilityService {
  constructor(private readonly db: DatabaseService) {}

  async overview(
    now = Date.now(),
  ): Promise<Array<ReliabilityScenario & { parameters?: ScenarioParameters; runs: ReliabilityRun[] }>> {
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
      parameters: SCENARIO_PARAMETERS[scenario.id],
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

  async runner(now = Date.now()): Promise<RunnerState> {
    const enabled = this.runsEnabled();
    const result = await this.db.query('SELECT * FROM support.reliability_runner WHERE runner_key = $1', [RUNNER_KEY]);
    const row = result.rows[0];
    const online = Boolean(row) && now - new Date(row.last_seen_at).getTime() <= RUNNER_SILENT_AFTER_MS;
    return { enabled, online, capabilities: online ? row.capabilities : [] };
  }

  async request(scenarioId: string, requested?: unknown): Promise<{ runId: string }> {
    if (!this.runsEnabled()) {
      throw new ForbiddenException({ code: 'RUNS_DISABLED', message: 'Starting runs from this page is disabled' });
    }
    if (!RELIABILITY_SCENARIOS.some((scenario) => scenario.id === scenarioId)) {
      throw new BadRequestException('unknown scenarioId');
    }
    const params = resolveParameters(scenarioId, requested ?? {});
    const runner = await this.runner();
    if (runner.online && !runner.capabilities.includes(scenarioId)) {
      throw new BadRequestException('The connected runner cannot run this scenario');
    }
    await this.db.query(
      `UPDATE support.reliability_runs SET status = 'ERROR', note = $1, updated_at = NOW()
       WHERE status = 'QUEUED' AND updated_at < NOW() - make_interval(secs => $2)`,
      [NOT_CLAIMED_NOTE, QUEUE_EXPIRY_MS / 1000],
    );
    const runId = `${scenarioId}-${randomUUID().slice(0, 12)}`;
    const inserted = await this.db.query(
      `INSERT INTO support.reliability_runs (run_id, scenario_id, status, target, params)
       SELECT $1, $2, 'QUEUED', $3, $5::jsonb
       WHERE NOT EXISTS (
         SELECT 1 FROM support.reliability_runs
         WHERE status = 'QUEUED' OR (status = 'RUNNING' AND updated_at >= NOW() - make_interval(secs => $4))
       )
       ON CONFLICT DO NOTHING
       RETURNING run_id`,
      [runId, scenarioId, 'waiting for runner', STALE_AFTER_MS / 1000, JSON.stringify(params)],
    );
    if (inserted.rows.length === 0) {
      throw new ConflictException({ code: 'RUN_IN_PROGRESS', message: 'Another run is queued or running' });
    }
    return { runId };
  }

  async claim(heartbeat: RunnerHeartbeat): Promise<ClaimedRun | null> {
    if (!heartbeat?.target || !Array.isArray(heartbeat.capabilities)) {
      throw new BadRequestException('target and capabilities are required');
    }
    await this.db.query(
      `INSERT INTO support.reliability_runner (runner_key, target, commit_sha, capabilities, last_seen_at)
       VALUES ($1, $2, $3, $4::jsonb, NOW())
       ON CONFLICT (runner_key) DO UPDATE SET
         target = EXCLUDED.target, commit_sha = EXCLUDED.commit_sha,
         capabilities = EXCLUDED.capabilities, last_seen_at = NOW()`,
      [RUNNER_KEY, heartbeat.target, heartbeat.commitSha ?? null, JSON.stringify(heartbeat.capabilities)],
    );
    if (heartbeat.busy || !this.runsEnabled()) return null;
    const claimed = await this.db.query(
      `UPDATE support.reliability_runs
       SET status = 'RUNNING', target = $1, commit_sha = $2, started_at = NOW(), updated_at = NOW()
       WHERE run_id = (
         SELECT run_id FROM support.reliability_runs
         WHERE status = 'QUEUED' AND scenario_id = ANY($3::text[])
         ORDER BY started_at LIMIT 1 FOR UPDATE SKIP LOCKED
       )
       RETURNING run_id, scenario_id, params`,
      [heartbeat.target, heartbeat.commitSha ?? null, heartbeat.capabilities],
    );
    const row = claimed.rows[0];
    return row ? { runId: row.run_id, scenarioId: row.scenario_id, params: row.params ?? {} } : null;
  }

  runsEnabled(): boolean {
    return process.env.RELIABILITY_RUNS_ENABLED === 'true';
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
    const unclaimed = row.status === 'QUEUED' && now - updatedAt.getTime() > QUEUE_EXPIRY_MS;
    return {
      runId: row.run_id,
      scenarioId: row.scenario_id,
      status: interrupted || unclaimed ? 'ERROR' : row.status,
      progress: row.progress,
      target: row.target,
      commitSha: row.commit_sha ?? undefined,
      note: interrupted
        ? 'The runner stopped reporting before the run finished'
        : unclaimed
          ? NOT_CLAIMED_NOTE
          : (row.note ?? undefined),
      metrics: row.metrics,
      checks: row.checks,
      params: row.params ?? {},
      startedAt: new Date(row.started_at).toISOString(),
      updatedAt: updatedAt.toISOString(),
    };
  }
}
