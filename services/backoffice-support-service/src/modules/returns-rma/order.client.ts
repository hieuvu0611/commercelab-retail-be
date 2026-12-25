import { Injectable, ServiceUnavailableException } from '@nestjs/common';
import { resolveInternalServiceToken } from '../../common/guards/jwt-auth.guard';
import { outboundSignal } from '../../common/http/outbound-timeout';

export interface OrderDetail {
  orderId: string;
  customerId: string;
  status: string;
  paymentMethod?: string;
  shippingFeeVnd: number;
  items: Array<{ skuId: string; skuName?: string; quantity: number; unitPriceVnd: number; lineDiscountVnd: number }>;
}

export interface ParcelDetail {
  shipmentId: string;
  warehouseId: string;
  status: string;
  items: Array<{ skuId: string; quantity: number; pickedQuantity: number; deliveredQuantity: number }>;
}

export interface ExchangeOrderInput {
  returnId: string;
  originalOrderId: string;
  warehouseId: string;
  attempt: number;
  items: Array<{ skuId: string; replacesSkuId: string; quantity: number }>;
}

export class ExchangeRefused extends Error {}

const REFUSAL_CODES = new Set([
  'EXCHANGE_PRICE_MISMATCH',
  'EXCHANGE_SKU_UNKNOWN',
  'INSUFFICIENT_STOCK',
  'EXCHANGE_FAILED',
  'EXCHANGE_INVALID',
  'ORDER_NOT_FOUND',
]);

@Injectable()
export class OrderClient {
  async getOrder(orderId: string): Promise<OrderDetail | undefined> {
    const response = await this.call('ORDER_SERVICE_URL', `/api/v1/orders/internal/${encodeURIComponent(orderId)}`);
    if (response.status === 404) return undefined;
    return this.data<OrderDetail>(response);
  }

  async listParcels(orderId: string): Promise<ParcelDetail[]> {
    const response = await this.call(
      'FULFILLMENT_SERVICE_URL',
      `/api/v1/shipments/internal/orders/${encodeURIComponent(orderId)}`,
    );
    return this.data<ParcelDetail[]>(response);
  }

  async createExchange(input: ExchangeOrderInput): Promise<{ orderId: string }> {
    const response = await this.call('ORDER_SERVICE_URL', '/api/v1/orders/internal/exchanges', input);
    if (response.ok) return this.data<{ orderId: string }>(response);
    const body = (await response.json().catch(() => ({}))) as { code?: string; message?: string };
    const message = body.message || `The order service refused the exchange (${response.status})`;
    if (body.code && REFUSAL_CODES.has(body.code)) throw new ExchangeRefused(message);
    throw new ServiceUnavailableException(message);
  }

  private async call(service: string, path: string, body?: unknown): Promise<Response> {
    const baseUrl = process.env[service]?.trim().replace(/\/$/, '');
    if (!baseUrl) throw new ServiceUnavailableException(`${service} is not configured`);
    try {
      return await fetch(`${baseUrl}${path}`, {
        method: body ? 'POST' : 'GET',
        headers: { 'Content-Type': 'application/json', 'X-Internal-Token': resolveInternalServiceToken(false) },
        ...(body ? { body: JSON.stringify(body) } : {}),
        signal: outboundSignal(),
      });
    } catch (error) {
      throw new ServiceUnavailableException(`${service} did not answer: ${error instanceof Error ? error.message : error}`);
    }
  }

  private async data<T>(response: Response): Promise<T> {
    if (!response.ok) throw new ServiceUnavailableException(`Order data is unavailable (${response.status})`);
    return ((await response.json()) as { data: T }).data;
  }
}
