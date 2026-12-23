import {
  BadRequestException,
  Injectable,
  Logger,
  ServiceUnavailableException,
  UnprocessableEntityException,
} from '@nestjs/common';
import { DatabaseService } from '../../database/database.service';
import { redactObject, redactText } from '../../common/privacy/pii-redactor';

export type AuditSource = 'IAM' | 'APPROVAL' | 'RETURNS' | 'CASES';

export interface AuditLogEntry {
  id: string;
  source: AuditSource;
  event: string;
  actorUserId: string;
  targetId: string;
  outcome: string;
  reason: string;
  detail: Record<string, unknown>;
  at: string;
}

export interface AuditLogQuery {
  source?: string;
  actorId?: string;
  event?: string;
  from?: string;
  to?: string;
  page?: string;
  limit?: string;
}

export interface AuditLogPage {
  items: AuditLogEntry[];
  total: number;
  page: number;
  pageCount: number;
  limit: number;
}

interface Filter {
  actorId: string;
  event: string;
  from: string | null;
  to: string | null;
  page: number;
  limit: number;
}

interface IamRow {
  id: string;
  event: string;
  actorUserId: string;
  targetUserId: string;
  outcome: string;
  reason: string;
  detail: Record<string, unknown> | null;
  at: string;
}

interface IamResponse {
  data: IamRow[];
  metadata: { total: number; page: number; pageCount: number; limit: number };
}

interface SupportRow {
  id: string;
  event: string;
  actor_user_id: string;
  target_id: string;
  reason: string;
  outcome: string;
  at: Date;
}

interface SupportSource {
  columns: string;
  outcome: string;
  from: string;
  actor: string;
  event: string;
  at: string;
  tieBreaker: string;
}

const SUPPORT_SOURCES: Record<Exclude<AuditSource, 'IAM'>, SupportSource> = {
  APPROVAL: {
    columns: `approval_id AS id, 'APPROVAL_' || status AS event,
      COALESCE(checker_user_id, maker_user_id) AS actor_user_id, reference_id AS target_id,
      COALESCE(decision_note, reason, '') AS reason, updated_at AS at`,
    outcome: `CASE status WHEN 'REJECTED' THEN 'REJECTED' WHEN 'PENDING' THEN 'PENDING' ELSE 'SUCCESS' END`,
    from: 'support.approval_requests',
    actor: 'COALESCE(checker_user_id, maker_user_id)',
    event: `'APPROVAL_' || status`,
    at: 'updated_at',
    tieBreaker: 'approval_id',
  },
  RETURNS: {
    columns: `id::text AS id, 'RETURN_' || status AS event, actor AS actor_user_id, rma_id AS target_id,
      COALESCE(note, '') AS reason, created_at AS at`,
    outcome: `CASE WHEN status = 'REJECTED' THEN 'REJECTED' WHEN status = 'REQUESTED' AND EXISTS (SELECT 1 FROM support.rma_requests r WHERE r.rma_id = rma_timeline.rma_id AND r.status = 'REQUESTED') THEN 'PENDING' ELSE 'SUCCESS' END`,
    from: 'support.rma_timeline',
    actor: 'actor',
    event: `'RETURN_' || status`,
    at: 'created_at',
    tieBreaker: 'rma_timeline.id',
  },
  CASES: {
    columns: `c.case_id || '-' || t.position AS id, 'CASE_UPDATE' AS event, t.entry->>'actor' AS actor_user_id,
      c.case_id AS target_id, COALESCE(t.entry->>'action', '') AS reason, (t.entry->>'at')::timestamptz AS at`,
    outcome: `'SUCCESS'`,
    from: `support.exception_cases c
      CROSS JOIN LATERAL jsonb_array_elements(c.timeline_json) WITH ORDINALITY AS t(entry, position)`,
    actor: `t.entry->>'actor'`,
    event: `'CASE_UPDATE'`,
    at: `(t.entry->>'at')::timestamptz`,
    tieBreaker: 'c.case_id DESC, t.position',
  },
};

const DEFAULT_LIMIT = 25;
const MAX_LIMIT = 100;
const MAX_PAGE = 1_000_000;
const IAM_TIMEOUT_MS = 5000;
const DATE_TIME = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}(:\d{2}(\.\d+)?)?(Z|[+-]\d{2}:\d{2})$/;

function parseFilter(query: AuditLogQuery): Filter {
  const errors: Record<string, string[]> = {};
  const wholeNumber = (name: 'page' | 'limit', fallback: number, max: number): number => {
    const raw = query[name];
    if (!raw) return fallback;
    const value = Number(raw);
    if (!Number.isInteger(value) || value < 1 || value > max) {
      errors[name] = [`${name} must be a whole number from 1 to ${max}`];
    }
    return value;
  };
  const moment = (name: 'from' | 'to'): string | null => {
    const raw = query[name];
    if (!raw) return null;
    if (!DATE_TIME.test(raw) || Number.isNaN(Date.parse(raw))) {
      errors[name] = [`${name} must be a date and time such as 2026-01-31T00:00:00Z`];
    }
    return raw;
  };
  const filter = {
    actorId: query.actorId ?? '',
    event: query.event ?? '',
    from: moment('from'),
    to: moment('to'),
    page: wholeNumber('page', 1, MAX_PAGE),
    limit: wholeNumber('limit', DEFAULT_LIMIT, MAX_LIMIT),
  };
  if (Object.keys(errors).length > 0) {
    throw new UnprocessableEntityException({
      code: 'VALIDATION_FAILED',
      message: 'Request validation failed',
      errors,
    });
  }
  return filter;
}

@Injectable()
export class AuditLogsService {
  private readonly logger = new Logger(AuditLogsService.name);

  constructor(private readonly db: DatabaseService) {}

  async listAuditLogs(query: AuditLogQuery, authorization: string | undefined): Promise<AuditLogPage> {
    const source = query.source || 'IAM';
    if (source !== 'IAM' && source !== 'APPROVAL' && source !== 'RETURNS' && source !== 'CASES') {
      throw new BadRequestException('source must be IAM, APPROVAL, RETURNS or CASES');
    }
    const filter = parseFilter(query);
    try {
      return source === 'IAM'
        ? await this.listFromIam(filter, authorization)
        : await this.listFromSupport(source, filter);
    } catch (error) {
      this.logger.error(redactText(`Audit source ${source} cannot be read: ${String(error)}`));
      throw new ServiceUnavailableException('The audit log cannot be read');
    }
  }

  private async listFromIam(filter: Filter, authorization: string | undefined): Promise<AuditLogPage> {
    const params = new URLSearchParams({ page: String(filter.page), limit: String(filter.limit) });
    for (const name of ['actorId', 'event', 'from', 'to'] as const) {
      const value = filter[name];
      if (value) params.set(name, value);
    }
    const base = process.env.IAM_SERVICE_URL || 'http://localhost:8087';
    const response = await fetch(`${base}/api/v1/admin/audit-logs?${params.toString()}`, {
      headers: authorization ? { Authorization: authorization } : {},
      signal: AbortSignal.timeout(IAM_TIMEOUT_MS),
    });
    if (!response.ok) throw new Error(`IAM answered ${response.status}`);
    const { data, metadata } = (await response.json()) as IamResponse;
    return {
      items: data.map((row) => ({
        id: `IAM-${row.id}`,
        source: 'IAM' as const,
        event: row.event,
        actorUserId: row.actorUserId || row.targetUserId,
        targetId: row.targetUserId,
        outcome: row.outcome,
        reason: redactText(row.reason),
        detail: redactObject(row.detail ?? {}) ?? {},
        at: row.at,
      })),
      total: metadata.total,
      page: metadata.page,
      pageCount: metadata.pageCount,
      limit: metadata.limit,
    };
  }

  private async listFromSupport(source: Exclude<AuditSource, 'IAM'>, filter: Filter): Promise<AuditLogPage> {
    const table = SUPPORT_SOURCES[source];
    const where = `FROM ${table.from}
      WHERE ($1::text = '' OR ${table.actor} = $1::text)
        AND ($2::text = '' OR ${table.event} = $2::text)
        AND ($3::timestamptz IS NULL OR ${table.at} >= $3::timestamptz)
        AND ($4::timestamptz IS NULL OR ${table.at} < $4::timestamptz)`;
    const conditions = [filter.actorId, filter.event, filter.from, filter.to];
    const count = await this.db.query<{ total: string }>(`SELECT count(*) AS total ${where}`, conditions);
    const rows = await this.db.query<SupportRow>(
      `SELECT ${table.columns}, ${table.outcome} AS outcome ${where}
       ORDER BY ${table.at} DESC, ${table.tieBreaker} DESC
       LIMIT $5 OFFSET $6`,
      [...conditions, filter.limit, (filter.page - 1) * filter.limit],
    );
    const total = Number(count.rows[0].total);
    return {
      items: rows.rows.map((row) => ({
        id: row.id,
        source,
        event: row.event,
        actorUserId: row.actor_user_id,
        targetId: row.target_id,
        outcome: row.outcome,
        reason: redactText(row.reason),
        detail: {},
        at: row.at.toISOString(),
      })),
      total,
      page: filter.page,
      pageCount: Math.ceil(total / filter.limit),
      limit: filter.limit,
    };
  }
}
