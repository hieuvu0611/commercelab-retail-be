import { ConflictException, Injectable, ServiceUnavailableException } from '@nestjs/common';
import { resolveInternalServiceToken } from '../../common/guards/jwt-auth.guard';

const TIMEOUT_MS = 3000;
const PATH = '/api/v1/internal/ledger/discrepancies';

export interface LedgerDiscrepancy {
  caseId: string;
  batchId: string;
  orderId: string;
  transactionRef: string;
  kind: string;
  status: string;
  discrepancyVnd: number;
  resolvedBy: string;
  resolutionNotes: string;
  evidenceReference: string;
}

@Injectable()
export class LedgerCaseClient {
  listOpen(): Promise<LedgerDiscrepancy[]> {
    return this.call<LedgerDiscrepancy[]>('GET', '');
  }

  find(caseId: string): Promise<LedgerDiscrepancy> {
    return this.call<LedgerDiscrepancy>('GET', `/${encodeURIComponent(caseId)}`);
  }

  async assign(caseId: string, ownerId: string, dueAt: string): Promise<void> {
    await this.call('PUT', `/${encodeURIComponent(caseId)}/assignment`, { ownerId, dueAt });
  }

  private async call<T>(method: 'GET' | 'PUT', path: string, body?: unknown): Promise<T> {
    const baseUrl = (process.env.LEDGER_SERVICE_URL || '').trim().replace(/\/$/, '');
    if (!baseUrl) {
      throw this.unavailable();
    }
    let response: Response;
    try {
      response = await fetch(`${baseUrl}${PATH}${path}`, {
        method,
        headers: { 'X-Internal-Token': resolveInternalServiceToken(false), 'Content-Type': 'application/json' },
        body: body ? JSON.stringify(body) : undefined,
        signal: AbortSignal.timeout(TIMEOUT_MS),
      });
    } catch (error) {
      console.error(`[backoffice-support-service] ledger ${method} ${path} failed:`, error);
      throw this.unavailable();
    }
    if (response.status === 409) {
      throw new ConflictException({
        code: 'LEDGER_CASE_RESOLVED',
        message: 'The ledger already resolved this discrepancy',
      });
    }
    if (!response.ok) {
      console.error(`[backoffice-support-service] ledger ${method} ${path} answered ${response.status}`);
      throw this.unavailable();
    }
    return ((await response.json()) as { data: T }).data;
  }

  private unavailable(): ServiceUnavailableException {
    return new ServiceUnavailableException({
      code: 'LEDGER_UNAVAILABLE',
      message: 'The ledger could not be reached. Try again shortly',
    });
  }
}
