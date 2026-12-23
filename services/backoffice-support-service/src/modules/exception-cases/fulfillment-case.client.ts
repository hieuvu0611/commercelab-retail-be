import { Injectable, ServiceUnavailableException } from '@nestjs/common';
import { resolveInternalServiceToken } from '../../common/guards/jwt-auth.guard';

const CLOSE_TIMEOUT_MS = 3000;

@Injectable()
export class FulfillmentCaseClient {
  async close(caseId: string): Promise<void> {
    const baseUrl = (process.env.FULFILLMENT_SERVICE_URL || '').trim().replace(/\/$/, '');
    if (!baseUrl) {
      throw this.unavailable();
    }
    let response: Response;
    try {
      response = await fetch(`${baseUrl}/api/v1/internal/cases/${encodeURIComponent(caseId)}/close`, {
        method: 'POST',
        headers: { 'X-Internal-Token': resolveInternalServiceToken(false) },
        signal: AbortSignal.timeout(CLOSE_TIMEOUT_MS),
      });
    } catch (error) {
      console.error(`[backoffice-support-service] closing warehouse case ${caseId} failed:`, error);
      throw this.unavailable();
    }
    if (!response.ok) {
      console.error(`[backoffice-support-service] closing warehouse case ${caseId} answered ${response.status}`);
      throw this.unavailable();
    }
  }

  private unavailable(): ServiceUnavailableException {
    return new ServiceUnavailableException({
      code: 'FULFILLMENT_UNAVAILABLE',
      message: 'The warehouse case could not be closed. Try again shortly',
    });
  }
}
