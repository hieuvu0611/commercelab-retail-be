import { BadRequestException, ConflictException, Injectable, NotFoundException, Optional } from '@nestjs/common';
import { DatabaseService } from '../../database/database.service';
import { LedgerCaseClient } from './ledger-case.client';

const CLOSURE_CONDITIONS = {
  PAYMENT_UNKNOWN_EXPIRED: 'The payment outcome is confirmed with the partner and the order and money match it',
  PICK_SHORTFALL: 'The missing units are found or written off and the customer has an agreed remedy',
  TRANSFER_DISCREPANCY: 'Both warehouses agree the received quantity and stock is adjusted with approval',
  SETTLEMENT_MISMATCH: 'The difference is explained with evidence and, for a ledger discrepancy, approved in the ledger',
  RECEIVING_SHORTAGE: 'The supplier delivers, credits or accepts the shortage in writing',
  CANCEL_ARBITRATION: 'The parcel is stopped or delivered and any money owed is refunded',
  PAYMENT_AMOUNT_MISMATCH: 'The collected amount is corrected or refunded and matches the order',
  DELIVERY_FAILED: 'The parcel is delivered or returned and the order and money match the outcome',
  PARTIAL_DELIVERY: 'Every unit is delivered, returned or refunded',
  STOCKTAKE_SHORTAGE: 'The shortage is found or adjusted with approval and affected orders are settled',
  REFUND_STUCK: 'The customer received the refund and the payment partner reference is recorded',
};

export type CaseCategory = keyof typeof CLOSURE_CONDITIONS;

export const UNCLASSIFIED_DIFFERENCE = 'The cause of the difference has not been classified';

export const LEDGER_CASE_PREFIX = 'CASE-LEDGER-';

export function ledgerCaseIdOf(caseId: string): string | null {
  return caseId.startsWith(LEDGER_CASE_PREFIX) ? caseId.slice(LEDGER_CASE_PREFIX.length) : null;
}

const MAX_OWNER_LENGTH = 64;

export interface CaseFollowUp {
  nextAction?: string;
  nextActionDueAt?: string;
  unknowns?: string;
  closureConditions?: string;
}

export type CaseStatus =
  | 'OPEN_UNASSIGNED'
  | 'ASSIGNED_IN_PROGRESS'
  | 'RESOLVED_WITH_EVIDENCE';

export interface TimelineEntry {
  at: string;
  actor: string;
  action: string;
  evidenceUrl?: string;
  note?: string;
  nextAction?: string;
  nextActionDueAt?: string;
}

export interface ExceptionCaseDoc {
  caseId: string;
  referenceId: string;
  category: CaseCategory;
  status: CaseStatus;
  ownerId: string | null;
  slaFirstAssignDueAt: string; // Section 17: Initial assignment SLA within 30 minutes
  nextActionDeadline: string;  // Deadline for next action / touch
  summary: string;
  nextAction: string;
  unknowns: string;
  closureConditions: string;
  resolutionEvidence?: string;
  createdAt: string;
  updatedAt: string;
  timeline: TimelineEntry[];
  isSlaOverdue?: boolean;
  isActionOverdue?: boolean;
  closureConditionsCode?: CaseCategory;
  unknownsCode?: 'DIFFERENCE_UNCLASSIFIED';
}

const EVIDENCE_PROTOCOLS = ['http:', 'https:'];

function assertEvidenceLink(value: string | undefined): void {
  if (!value) return;
  if (!URL.canParse(value) || !EVIDENCE_PROTOCOLS.includes(new URL(value).protocol)) {
    throw new BadRequestException('evidenceUrl must be an http or https link');
  }
}

function readFollowUp(input: CaseFollowUp): CaseFollowUp {
  const followUp: CaseFollowUp = {};
  for (const key of ['nextAction', 'unknowns', 'closureConditions'] as const) {
    const value = input[key];
    if (value === undefined) continue;
    if (typeof value !== 'string') {
      throw new BadRequestException(`${key} must be text`);
    }
    followUp[key] = value.trim();
  }
  if (input.nextActionDueAt) {
    const due = new Date(input.nextActionDueAt);
    if (!(due.getTime() > Date.now())) {
      throw new BadRequestException({
        code: 'CASE_DUE_TIME_NOT_FUTURE',
        message: 'nextActionDueAt must be a future ISO date and time',
      });
    }
    followUp.nextActionDueAt = due.toISOString();
  }
  return followUp;
}

function withFollowUp(item: ExceptionCaseDoc, followUp: CaseFollowUp): ExceptionCaseDoc {
  return {
    ...item,
    nextAction: followUp.nextAction ?? item.nextAction,
    unknowns: followUp.unknowns ?? item.unknowns,
    closureConditions: followUp.closureConditions || item.closureConditions,
    nextActionDeadline: followUp.nextActionDueAt ?? item.nextActionDeadline,
  };
}

const lastEntry = (item: ExceptionCaseDoc): string => JSON.stringify(item.timeline.slice(-1));

function progressParams(item: ExceptionCaseDoc, followUp: CaseFollowUp): (string | null)[] {
  return [
    lastEntry(item),
    item.updatedAt,
    followUp.nextAction ?? null,
    followUp.nextActionDueAt ?? null,
    followUp.unknowns ?? null,
    followUp.closureConditions || null,
  ];
}

function present(item: ExceptionCaseDoc): ExceptionCaseDoc {
  const now = Date.now();
  return {
    ...item,
    isSlaOverdue: item.status === 'OPEN_UNASSIGNED' && now > new Date(item.slaFirstAssignDueAt).getTime(),
    isActionOverdue: item.status !== 'RESOLVED_WITH_EVIDENCE' && now > new Date(item.nextActionDeadline).getTime(),
    closureConditionsCode: item.closureConditions === CLOSURE_CONDITIONS[item.category] ? item.category : undefined,
    unknownsCode: item.unknowns === UNCLASSIFIED_DIFFERENCE ? 'DIFFERENCE_UNCLASSIFIED' : undefined,
  };
}

@Injectable()
export class ExceptionCasesService {
  // In-memory store used only when DatabaseService is omitted (unit tests).
  private readonly cases = new Map<string, ExceptionCaseDoc>();

  constructor(
    @Optional() private readonly db?: DatabaseService,
    @Optional() private readonly ledger?: LedgerCaseClient,
  ) {
    if (!this.db) {
      this.seedInMemory();
    }
  }

  private seedInMemory(): void {
    const now = Date.now();
    const sc11Case: ExceptionCaseDoc = {
      caseId: 'CASE-SC11-001',
      referenceId: 'O-001',
      category: 'SETTLEMENT_MISMATCH',
      status: 'ASSIGNED_IN_PROGRESS',
      ownerId: 'finance-an',
      slaFirstAssignDueAt: new Date(now - 10 * 60 * 1000).toISOString(),
      nextActionDeadline: new Date(now + 90 * 60 * 1000).toISOString(),
      summary: 'Period T+1 reconciliation for O-001: expected 653,400 VND, received 650,000 VND -> 3,400 VND shortfall (SC11)',
      nextAction: 'Match the bank statement line with the collection',
      unknowns: 'Whether the 3,400 VND is a bank charge or a short payout',
      closureConditions: CLOSURE_CONDITIONS.SETTLEMENT_MISMATCH,
      createdAt: new Date(now - 40 * 60 * 1000).toISOString(),
      updatedAt: new Date(now - 10 * 60 * 1000).toISOString(),
      timeline: [
        {
          at: new Date(now - 40 * 60 * 1000).toISOString(),
          actor: 'LEDGER_RECONCILIATION_ENGINE',
          action: 'Auto-opened 3,400 VND discrepancy case; original 660,000 VND collection preserved (I06)',
          evidenceUrl: 'https://commerce-lab-retail-assets.s3.ap-southeast-1.amazonaws.com/settlements/2026-10-26.csv',
        },
        {
          at: new Date(now - 10 * 60 * 1000).toISOString(),
          actor: 'ops-lead',
          action: 'Assigned to finance-an within 30-minute SLA',
        },
      ],
    };

    const sc09Case: ExceptionCaseDoc = {
      caseId: 'CASE-SC09-001',
      referenceId: 'PO-202611-001',
      category: 'RECEIVING_SHORTAGE',
      status: 'OPEN_UNASSIGNED',
      ownerId: null,
      slaFirstAssignDueAt: new Date(now + 15 * 60 * 1000).toISOString(),
      nextActionDeadline: new Date(now + 60 * 60 * 1000).toISOString(),
      summary: 'Receiving inspection on PO-202611-001 found 2 missing City Backpacks and 1 damaged seal (SC09)',
      nextAction: '',
      unknowns: '',
      closureConditions: CLOSURE_CONDITIONS.RECEIVING_SHORTAGE,
      createdAt: new Date(now - 15 * 60 * 1000).toISOString(),
      updatedAt: new Date(now - 15 * 60 * 1000).toISOString(),
      timeline: [
        {
          at: new Date(now - 15 * 60 * 1000).toISOString(),
          actor: 'warehouse-qc',
          action: 'Recorded receiving shortage and opened exception case',
          evidenceUrl: 'https://commerce-lab-retail-assets.s3.ap-southeast-1.amazonaws.com/receiving/po-001-damage.jpg',
        },
      ],
    };

    this.cases.set(sc11Case.caseId, sc11Case);
    this.cases.set(sc09Case.caseId, sc09Case);
  }

  private mapRow(row: any): ExceptionCaseDoc {
    const timeline: TimelineEntry[] = Array.isArray(row.timeline_json)
      ? row.timeline_json
      : typeof row.timeline_json === 'string'
      ? JSON.parse(row.timeline_json)
      : [];
    return present({
      caseId: row.case_id,
      referenceId: row.reference_id,
      category: row.category,
      status: row.status,
      ownerId: row.owner_id ?? null,
      slaFirstAssignDueAt: new Date(row.sla_first_assign_due_at).toISOString(),
      nextActionDeadline: new Date(row.next_action_deadline).toISOString(),
      summary: row.summary,
      nextAction: row.next_action,
      unknowns: row.unknowns,
      closureConditions: row.closure_conditions,
      resolutionEvidence: row.resolution_evidence ?? undefined,
      createdAt: new Date(row.created_at).toISOString(),
      updatedAt: new Date(row.updated_at).toISOString(),
      timeline,
    });
  }

  async createCase(data: {
    caseId?: string;
    referenceId: string;
    category: CaseCategory;
    summary: string;
    actor?: string;
    evidenceUrl?: string;
  } & CaseFollowUp): Promise<ExceptionCaseDoc> {
    if (!data.referenceId || !data.category || !data.summary) {
      throw new BadRequestException('referenceId, category, and summary are required');
    }
    if (!Object.hasOwn(CLOSURE_CONDITIONS, data.category)) {
      throw new BadRequestException(`Unknown case category ${data.category}`);
    }
    assertEvidenceLink(data.evidenceUrl);
    const followUp = readFollowUp(data);

    const now = new Date();
    const caseId = data.caseId || `CASE-${Date.now()}-${Math.floor(Math.random() * 1000)}`;
    const slaFirstAssignDueAt = new Date(now.getTime() + 30 * 60 * 1000).toISOString();
    const nextActionDeadline = new Date(now.getTime() + 2 * 60 * 60 * 1000).toISOString();
    const nowIso = now.toISOString();

    const base: ExceptionCaseDoc = {
      caseId,
      referenceId: data.referenceId,
      category: data.category,
      status: 'OPEN_UNASSIGNED',
      ownerId: null,
      slaFirstAssignDueAt,
      nextActionDeadline,
      summary: data.summary,
      nextAction: '',
      unknowns: '',
      closureConditions: CLOSURE_CONDITIONS[data.category],
      createdAt: nowIso,
      updatedAt: nowIso,
      timeline: [
        {
          at: nowIso,
          actor: data.actor || 'SYSTEM_MONITOR',
          action: `Opened exception case: ${data.summary}`,
          evidenceUrl: data.evidenceUrl,
        },
      ],
    };
    const record = withFollowUp(base, followUp);

    if (!this.db) {
      if (!this.cases.has(caseId)) {
        this.cases.set(caseId, record);
      }
      return this.getCase(caseId);
    }

    const inserted = await this.db.query(
      `INSERT INTO support.exception_cases (
        case_id, reference_id, category, status, owner_id,
        sla_first_assign_due_at, next_action_deadline, summary,
        timeline_json, created_at, updated_at, next_action, unknowns, closure_conditions
      ) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9::jsonb,$10,$11,$12,$13,$14)
      ON CONFLICT (case_id) DO NOTHING`,
      [
        record.caseId,
        record.referenceId,
        record.category,
        record.status,
        record.ownerId,
        record.slaFirstAssignDueAt,
        record.nextActionDeadline,
        record.summary,
        JSON.stringify(record.timeline),
        record.createdAt,
        record.updatedAt,
        record.nextAction,
        record.unknowns,
        record.closureConditions,
      ],
    );
    return inserted.rowCount ? present(record) : this.getCase(caseId);
  }

  async assignCase(caseId: string, ownerId: string, actor: string, input: CaseFollowUp = {}): Promise<ExceptionCaseDoc> {
    const found = await this.getCase(caseId);
    if (!ownerId || ownerId.length > MAX_OWNER_LENGTH) {
      throw new BadRequestException(`ownerId of at most ${MAX_OWNER_LENGTH} characters is required for assignment`);
    }
    const followUp = readFollowUp(input);

    const nowIso = new Date().toISOString();
    const withinSla = new Date() <= new Date(found.slaFirstAssignDueAt);
    const item: ExceptionCaseDoc = {
      ...withFollowUp(found, followUp),
      ownerId,
      status: found.status === 'OPEN_UNASSIGNED' ? 'ASSIGNED_IN_PROGRESS' : found.status,
      updatedAt: nowIso,
      timeline: [
        ...found.timeline,
        {
          at: nowIso,
          actor,
          action: `Assigned case to ${ownerId} (${withinSla ? 'Within 30m SLA' : 'Overdue 30m SLA'})`,
          nextAction: followUp.nextAction,
          nextActionDueAt: followUp.nextActionDueAt,
        },
      ],
    };

    await this.shareWithLedger(item);
    if (!this.db) {
      this.cases.set(caseId, item);
      return present(item);
    }
    await this.db.query(
      `UPDATE support.exception_cases
       SET owner_id = $1,
           status = CASE WHEN status = 'OPEN_UNASSIGNED' THEN 'ASSIGNED_IN_PROGRESS' ELSE status END,
           timeline_json = timeline_json || $2::jsonb, updated_at = $3,
           next_action = COALESCE($4, next_action), next_action_deadline = COALESCE($5, next_action_deadline),
           unknowns = COALESCE($6, unknowns), closure_conditions = COALESCE($7, closure_conditions)
       WHERE case_id = $8`,
      [ownerId, ...progressParams(item, followUp), caseId],
    );
    return present(item);
  }

  async appendTimeline(
    caseId: string,
    entry: { actor: string; action: string; evidenceUrl?: string; note?: string } & CaseFollowUp,
  ): Promise<ExceptionCaseDoc> {
    assertEvidenceLink(entry.evidenceUrl);
    const followUp = readFollowUp(entry);
    const found = await this.getCase(caseId);
    const nowIso = new Date().toISOString();
    const item: ExceptionCaseDoc = {
      ...withFollowUp(found, followUp),
      updatedAt: nowIso,
      timeline: [
        ...found.timeline,
        {
          at: nowIso,
          actor: entry.actor,
          action: entry.action,
          evidenceUrl: entry.evidenceUrl,
          note: entry.note,
          nextAction: followUp.nextAction,
          nextActionDueAt: followUp.nextActionDueAt,
        },
      ],
    };

    if (followUp.nextActionDueAt && item.status !== 'RESOLVED_WITH_EVIDENCE') {
      await this.shareWithLedger(item);
    }
    if (!this.db) {
      this.cases.set(caseId, item);
      return present(item);
    }
    await this.db.query(
      `UPDATE support.exception_cases
       SET timeline_json = timeline_json || $1::jsonb, updated_at = $2,
           next_action = COALESCE($3, next_action), next_action_deadline = COALESCE($4, next_action_deadline),
           unknowns = COALESCE($5, unknowns), closure_conditions = COALESCE($6, closure_conditions)
       WHERE case_id = $7`,
      [...progressParams(item, followUp), caseId],
    );
    return present(item);
  }

  private async shareWithLedger(item: ExceptionCaseDoc): Promise<void> {
    const ledgerId = ledgerCaseIdOf(item.caseId);
    if (!ledgerId) return;
    await this.requireLedger().assign(ledgerId, item.ownerId ?? '', item.nextActionDeadline);
  }

  private requireLedger(): LedgerCaseClient {
    if (!this.ledger) {
      throw new Error('LedgerCaseClient is required for ledger cases');
    }
    return this.ledger;
  }

  async ensureResolvable(caseId: string, evidence: string, note?: string): Promise<ExceptionCaseDoc> {
    const item = await this.getCase(caseId);
    if (item.status === 'RESOLVED_WITH_EVIDENCE') {
      return item;
    }
    if (!item.ownerId) {
      throw new ConflictException({
        code: 'CASE_HAS_NO_OWNER',
        message: 'Assign an owner before resolving this case',
      });
    }
    if (!evidence && !note) {
      throw new BadRequestException('Resolution requires evidence or detailed explanation note (Section 17)');
    }
    const ledgerId = ledgerCaseIdOf(caseId);
    if (ledgerId && (await this.requireLedger().find(ledgerId)).status !== 'RESOLVED') {
      throw new ConflictException({
        code: 'LEDGER_CASE_OPEN',
        message: 'Resolve this discrepancy in the ledger first',
      });
    }
    return item;
  }

  async resolveCase(
    caseId: string,
    actor: string,
    evidence: string,
    note?: string,
  ): Promise<ExceptionCaseDoc> {
    const found = await this.ensureResolvable(caseId, evidence, note);
    if (found.status === 'RESOLVED_WITH_EVIDENCE') {
      return found;
    }
    return this.markResolved(
      found,
      actor,
      evidence || note,
      `Resolved exception case with evidence: ${note || evidence}`,
      evidence,
      note,
    );
  }

  async closeFromSource(caseId: string, actor: string, resolution: string): Promise<ExceptionCaseDoc> {
    const found = await this.getCase(caseId);
    if (found.status === 'RESOLVED_WITH_EVIDENCE') {
      return found;
    }
    return this.markResolved(found, actor, resolution, resolution);
  }

  private async markResolved(
    found: ExceptionCaseDoc,
    actor: string,
    resolution: string | undefined,
    action: string,
    evidenceUrl?: string,
    note?: string,
  ): Promise<ExceptionCaseDoc> {
    const nowIso = new Date().toISOString();
    const item: ExceptionCaseDoc = {
      ...found,
      status: 'RESOLVED_WITH_EVIDENCE',
      resolutionEvidence: resolution,
      updatedAt: nowIso,
      timeline: [...found.timeline, { at: nowIso, actor, action, evidenceUrl, note }],
    };

    if (this.db) {
      await this.db.query(
        `UPDATE support.exception_cases
         SET status = $1, resolution_evidence = $2, timeline_json = timeline_json || $3::jsonb, updated_at = $4
         WHERE case_id = $5`,
        [item.status, item.resolutionEvidence, lastEntry(item), item.updatedAt, item.caseId],
      );
    } else {
      this.cases.set(item.caseId, item);
    }
    return present(item);
  }

  async getCase(caseId: string): Promise<ExceptionCaseDoc> {
    if (!this.db) {
      const item = this.cases.get(caseId);
      if (!item) {
        throw new NotFoundException(`Exception case ${caseId} not found`);
      }
      return present(item);
    }

    const res = await this.db.query(
      'SELECT * FROM support.exception_cases WHERE case_id = $1',
      [caseId],
    );
    if (res.rows.length === 0) {
      throw new NotFoundException(`Exception case ${caseId} not found`);
    }
    return this.mapRow(res.rows[0]);
  }

  async listCases(filters?: {
    status?: string;
    category?: string;
    ownerId?: string;
    overdueOnly?: boolean;
  }): Promise<ExceptionCaseDoc[]> {
    let list: ExceptionCaseDoc[];

    if (!this.db) {
      list = Array.from(this.cases.values()).map(present);
    } else {
      const res = await this.db.query(
        'SELECT * FROM support.exception_cases ORDER BY created_at DESC',
      );
      list = res.rows.map((r) => this.mapRow(r));
    }

    if (filters?.status) {
      list = list.filter((c) => c.status === filters.status);
    }
    if (filters?.category) {
      list = list.filter((c) => c.category === filters.category);
    }
    if (filters?.ownerId) {
      list = list.filter((c) => c.ownerId === filters.ownerId);
    }
    if (filters?.overdueOnly) {
      list = list.filter((c) => c.isSlaOverdue);
    }

    return list.sort((a, b) => new Date(b.createdAt).getTime() - new Date(a.createdAt).getTime());
  }

  async listOpenCases(): Promise<ExceptionCaseDoc[]> {
    return this.listCases();
  }
}
