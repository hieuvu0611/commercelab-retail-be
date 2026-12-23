import { Injectable, OnModuleDestroy, OnModuleInit } from '@nestjs/common';
import { DatabaseService } from '../../database/database.service';
import { ExceptionCasesService } from './exception-cases.service';

const DEFAULT_SWEEP_MS = 60_000;
const DEFAULT_STUCK_AFTER_HOURS = 24;

function positiveInteger(name: string, fallback: number): number {
  const raw = process.env[name]?.trim();
  if (!raw) return fallback;
  const value = Number(raw);
  if (!Number.isInteger(value) || value <= 0) {
    throw new Error(`${name} must be a positive integer`);
  }
  return value;
}

@Injectable()
export class StuckRefundSweeper implements OnModuleInit, OnModuleDestroy {
  private timer?: NodeJS.Timeout;

  constructor(
    private readonly db: DatabaseService,
    private readonly cases: ExceptionCasesService,
  ) {}

  onModuleInit(): void {
    const everyMs = positiveInteger('REFUND_STUCK_SWEEP_MS', DEFAULT_SWEEP_MS);
    positiveInteger('REFUND_STUCK_AFTER_HOURS', DEFAULT_STUCK_AFTER_HOURS);
    this.timer = setInterval(() => void this.sweep(), everyMs);
    this.timer.unref();
  }

  onModuleDestroy(): void {
    clearInterval(this.timer);
  }

  async sweep(): Promise<void> {
    try {
      const afterHours = positiveInteger('REFUND_STUCK_AFTER_HOURS', DEFAULT_STUCK_AFTER_HOURS);
      const stuck = await this.db.query<{ rma_id: string }>(
        `SELECT rma_id FROM support.rma_requests
         WHERE status IN ('QC_PASSED', 'REFUND_PENDING') AND updated_at < NOW() - make_interval(hours => $1)`,
        [afterHours],
      );
      for (const { rma_id: rmaId } of stuck.rows) {
        await this.cases.createCase({
          caseId: `CASE-REFUND-${rmaId}`,
          referenceId: rmaId,
          category: 'REFUND_STUCK',
          summary: `The refund of return ${rmaId} is still unpaid after ${afterHours} hours`,
          actor: 'STUCK_REFUND_SWEEPER',
        });
      }
    } catch (error) {
      console.error('[backoffice-support-service] stuck refund sweep failed, retrying on the next tick:', error);
    }
  }
}
