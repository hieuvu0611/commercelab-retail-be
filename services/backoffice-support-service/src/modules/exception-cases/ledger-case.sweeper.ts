import { Injectable, OnModuleDestroy, OnModuleInit } from '@nestjs/common';
import { ExceptionCasesService, LEDGER_CASE_PREFIX, ledgerCaseIdOf } from './exception-cases.service';
import { LedgerCaseClient, LedgerDiscrepancy } from './ledger-case.client';

const DEFAULT_SWEEP_MS = 60_000;
const ACTOR = 'LEDGER_RECONCILIATION_SYNC';

@Injectable()
export class LedgerCaseSweeper implements OnModuleInit, OnModuleDestroy {
  private timer?: NodeJS.Timeout;

  constructor(
    private readonly ledger: LedgerCaseClient,
    private readonly cases: ExceptionCasesService,
  ) {}

  onModuleInit(): void {
    const everyMs = Number(process.env.LEDGER_CASE_SWEEP_MS?.trim() || DEFAULT_SWEEP_MS);
    if (!Number.isInteger(everyMs) || everyMs <= 0) {
      throw new Error('LEDGER_CASE_SWEEP_MS must be a positive integer');
    }
    if (!process.env.LEDGER_SERVICE_URL?.trim()) {
      console.warn('[backoffice-support-service] LEDGER_SERVICE_URL is not set; ledger discrepancies stay out of the case queue');
      return;
    }
    this.timer = setInterval(() => void this.sweep(), everyMs);
    this.timer.unref();
  }

  onModuleDestroy(): void {
    clearInterval(this.timer);
  }

  async sweep(): Promise<void> {
    try {
      const open = await this.ledger.listOpen();
      for (const item of open) {
        await this.attempt(item.caseId, () => this.mirror(item));
      }
      await this.closeResolved(new Set(open.map((item) => item.caseId)));
    } catch (error) {
      console.error('[backoffice-support-service] ledger case sweep failed, retrying on the next tick:', error);
    }
  }

  private async mirror(item: LedgerDiscrepancy): Promise<void> {
    await this.cases.createCase({
      caseId: `${LEDGER_CASE_PREFIX}${item.caseId}`,
      referenceId: item.orderId || item.transactionRef || item.caseId,
      category: 'SETTLEMENT_MISMATCH',
      summary: `Settlement discrepancy of ${item.discrepancyVnd} VND (${item.kind}) in batch ${item.batchId || 'none'}`,
      unknowns: 'The cause of the difference has not been classified',
      actor: ACTOR,
    });
  }

  private async closeResolved(openIds: Set<string>): Promise<void> {
    const queued = await this.cases.listCases({ category: 'SETTLEMENT_MISMATCH' });
    for (const { caseId, status } of queued) {
      const ledgerId = ledgerCaseIdOf(caseId);
      if (!ledgerId || status === 'RESOLVED_WITH_EVIDENCE' || openIds.has(ledgerId)) continue;
      await this.attempt(ledgerId, async () => {
        const found = await this.ledger.find(ledgerId);
        if (found.status !== 'RESOLVED') return;
        const evidence = found.evidenceReference ? ` (evidence ${found.evidenceReference})` : '';
        await this.cases.closeFromSource(
          caseId,
          ACTOR,
          `Resolved in the ledger by ${found.resolvedBy}: ${found.resolutionNotes}${evidence}`,
        );
      });
    }
  }

  private async attempt(ledgerId: string, work: () => Promise<void>): Promise<void> {
    try {
      await work();
    } catch (error) {
      console.error(`[backoffice-support-service] ledger case ${ledgerId} was not synced:`, error);
    }
  }
}
