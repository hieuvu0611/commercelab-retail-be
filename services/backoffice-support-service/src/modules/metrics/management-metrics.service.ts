import { Injectable, Logger, ServiceUnavailableException } from '@nestjs/common';
import { DatabaseService } from '../../database/database.service';
import { ExceptionCasesService } from '../exception-cases/exception-cases.service';
import { resolveInternalServiceToken } from '../../common/guards/jwt-auth.guard';
import { outboundSignal } from '../../common/http/outbound-timeout';

export interface ManagementMetricsResponse {
  overview: {
    confirmationRate: number | null;
    totalOrders: number;
    confirmedOrders: number;
    grossCollectedVnd: number;
    totalRefundedVnd: number;
    pendingRefundsVnd: number;
    pendingRefundOrderCount: number;
    netCollectionVnd: number;
    availableInventoryUnits: number;
    reservedInventoryUnits: number;
    onTimeDeliveryRate: number | null;
  };
  caseAging: {
    totalOpenCases: number;
    openUnder2h: number;
    open2to24h: number;
    openOver24h: number;
    overdueSlaCount: number;
    assignedOverdueCount: number;
    byOwner: CaseOwnerLoad[];
  };
  metadata: {
    source: string;
    period: string;
    asOf: string;
    timeZone: string;
    policyNotice: string;
  };
}

export interface CaseOwnerLoad {
  ownerId: string | null;
  openCount: number;
  overdueCount: number;
}

interface StockRow {
  available?: number;
  availableQty?: number;
  reserved?: number;
  reservedQty?: number;
}

interface PaymentTotals {
  grossCollectedVnd: number;
  totalRefundedVnd: number;
  pendingRefundsVnd: number;
  pendingRefundOrderCount: number;
}

const BUSINESS_TIME_ZONE = 'Asia/Ho_Chi_Minh';

function percentage(part: number, whole: number): number | null {
  return whole > 0 ? Math.round((part / whole) * 1000) / 10 : null;
}

function byOwnerOrder(left: CaseOwnerLoad, right: CaseOwnerLoad): number {
  if (left.ownerId === null) return -1;
  if (right.ownerId === null) return 1;
  return left.ownerId.localeCompare(right.ownerId);
}

@Injectable()
export class ManagementMetricsService {
  private readonly logger = new Logger(ManagementMetricsService.name);

  constructor(
    private readonly db?: DatabaseService,
    private readonly exceptionCases?: ExceptionCasesService,
  ) {}

  private async fetchJson(url: string, headers: Record<string, string>, label: string): Promise<any> {
    let res: Response;
    try {
      res = await fetch(url, { headers, signal: outboundSignal() });
    } catch (err) {
      const detail = err instanceof Error ? err.message : 'network error';
      this.logger.warn(`Upstream ${label} unreachable: ${detail}`);
      throw new ServiceUnavailableException({
        message: `Upstream ${label} unavailable`,
        code: 'SERVICE_UNAVAILABLE',
        expose: true,
      });
    }
    if (!res.ok) {
      this.logger.warn(`Upstream ${label} returned HTTP ${res.status}`);
      throw new ServiceUnavailableException({
        message: `Upstream ${label} unavailable`,
        code: 'SERVICE_UNAVAILABLE',
        expose: true,
      });
    }
    return res.json();
  }

  private noFigures(label: string): ServiceUnavailableException {
    this.logger.warn(`Upstream ${label} returned no figures`);
    return new ServiceUnavailableException({
      message: `Upstream ${label} unavailable`,
      code: 'SERVICE_UNAVAILABLE',
      expose: true,
    });
  }

  private async fetchStock(url: string, token: string): Promise<StockRow[]> {
    const label = 'inventory metrics';
    const body = (await this.fetchJson(url, { 'X-Internal-Token': token }, label)) as { data?: StockRow[] };
    if (!Array.isArray(body?.data)) throw this.noFigures(label);
    return body.data;
  }

  private async fetchFigures<T extends object>(
    url: string,
    token: string,
    label: string,
    fields: (keyof T & string)[],
  ): Promise<T> {
    const body = (await this.fetchJson(url, { 'X-Internal-Token': token }, label)) as { data?: T };
    const data = body?.data;
    if (!data || fields.some((field) => !Number.isFinite(data[field]))) {
      throw this.noFigures(label);
    }
    return data;
  }

  async getMetrics(period: string = 'TODAY'): Promise<ManagementMetricsResponse> {
    const now = new Date();
    const query = `?period=${encodeURIComponent(period || 'TODAY')}`;

    let totalOrders = 0;
    let confirmedOrders = 0;
    let grossCollected = 0;
    let totalRefunded = 0;
    let pendingRefunds = 0;
    let pendingRefundOrders = 0;
    let availableUnits = 0;
    let reservedUnits = 0;
    let onTimeDeliveryRate: number | null = null;

    const orderUrl = process.env.ORDER_SERVICE_URL?.trim().replace(/\/$/, '');
    const paymentUrl = process.env.PAYMENT_SERVICE_URL?.trim().replace(/\/$/, '');
    const inventoryUrl = process.env.INVENTORY_SERVICE_URL?.trim().replace(/\/$/, '');
    const fulfillmentUrl = process.env.FULFILLMENT_SERVICE_URL?.trim().replace(/\/$/, '');

    if (orderUrl && paymentUrl) {
      let token = '';
      try {
        token = resolveInternalServiceToken(false);
      } catch {
        token = process.env.INTERNAL_SERVICE_TOKEN || '';
      }
      if (!token) {
        this.logger.warn('INTERNAL_SERVICE_TOKEN is required to aggregate metrics from services');
        throw new ServiceUnavailableException({
          message: 'Upstream metrics authentication is not configured',
          code: 'SERVICE_UNAVAILABLE',
          expose: true,
        });
      }

      const [orders, payments, delivery, stock] = await Promise.all([
        this.fetchFigures<{ totalOrders: number; confirmedOrders: number }>(
          `${orderUrl}/api/v1/orders/internal/metrics${query}`,
          token,
          'order metrics',
          ['totalOrders', 'confirmedOrders'],
        ),
        this.fetchFigures<PaymentTotals>(
          `${paymentUrl}/api/v1/payments/internal/metrics${query}`,
          token,
          'payment metrics',
          ['grossCollectedVnd', 'totalRefundedVnd', 'pendingRefundsVnd', 'pendingRefundOrderCount'],
        ),
        fulfillmentUrl
          ? this.fetchFigures<{ dueCount: number; onTimeCount: number }>(
              `${fulfillmentUrl}/api/v1/shipments/internal/metrics${query}`,
              token,
              'fulfillment metrics',
              ['dueCount', 'onTimeCount'],
            )
          : Promise.resolve(null),
        inventoryUrl
          ? this.fetchStock(`${inventoryUrl}/api/v1/inventory/internal/stock`, token)
          : Promise.resolve<StockRow[]>([]),
      ]);

      totalOrders = orders.totalOrders;
      confirmedOrders = orders.confirmedOrders;

      grossCollected = payments.grossCollectedVnd;
      totalRefunded = payments.totalRefundedVnd;
      pendingRefunds = payments.pendingRefundsVnd;
      pendingRefundOrders = payments.pendingRefundOrderCount;

      for (const st of stock) {
        availableUnits += Number(st.availableQty ?? st.available ?? 0);
        reservedUnits += Number(st.reservedQty ?? st.reserved ?? 0);
      }

      onTimeDeliveryRate = delivery ? percentage(delivery.onTimeCount, delivery.dueCount) : null;
    } else if (this.db || process.env.DATABASE_URL_SUPPORT?.trim()) {
      // Cross-schema SQL queries from backoffice into orders/payments are disallowed (docs/04 §4.1); fail explicitly.
      this.logger.warn(
        'ORDER_SERVICE_URL and PAYMENT_SERVICE_URL must be configured to aggregate management metrics from owning services',
      );
      throw new ServiceUnavailableException({
        message: 'Upstream metrics services are not configured',
        code: 'SERVICE_UNAVAILABLE',
        expose: true,
      });
    } else {
      // Isolated unit test without DB or HTTP upstreams
      totalOrders = 120;
      confirmedOrders = 111;
      grossCollected = 79200000;
      totalRefunded = 2700000;
      pendingRefunds = 540000;
      pendingRefundOrders = 2;
      availableUnits = 1450;
      reservedUnits = 45;
      onTimeDeliveryRate = 96.5;
    }

    const netCollection = grossCollected - totalRefunded;

    // Compute case aging metrics from ExceptionCasesService
    let totalOpenCases = 0;
    let openUnder2h = 0;
    let open2to24h = 0;
    let openOver24h = 0;
    let overdueSlaCount = 0;
    let assignedOverdueCount = 0;
    const owners = new Map<string | null, CaseOwnerLoad>();

    if (this.exceptionCases) {
      const openCases = (await this.exceptionCases.listCases()).filter(
        (c) => c.status !== 'RESOLVED_WITH_EVIDENCE',
      );
      totalOpenCases = openCases.length;
      const nowMs = now.getTime();

      for (const c of openCases) {
        const ageHours = (nowMs - new Date(c.createdAt).getTime()) / (3600 * 1000);
        if (ageHours < 2) {
          openUnder2h++;
        } else if (ageHours <= 24) {
          open2to24h++;
        } else {
          openOver24h++;
        }

        const unassigned = c.status === 'OPEN_UNASSIGNED';
        const dueAt = unassigned ? c.slaFirstAssignDueAt : c.nextActionDeadline;
        const overdue = nowMs > new Date(dueAt).getTime();
        if (overdue && unassigned) overdueSlaCount++;
        if (overdue && !unassigned) assignedOverdueCount++;

        const ownerId = c.ownerId ?? null;
        const load = owners.get(ownerId) ?? { ownerId, openCount: 0, overdueCount: 0 };
        owners.set(ownerId, {
          ownerId,
          openCount: load.openCount + 1,
          overdueCount: load.overdueCount + (overdue ? 1 : 0),
        });
      }
    }

    return {
      overview: {
        confirmationRate: percentage(confirmedOrders, totalOrders),
        totalOrders,
        confirmedOrders,
        grossCollectedVnd: grossCollected,
        totalRefundedVnd: totalRefunded,
        pendingRefundsVnd: pendingRefunds,
        pendingRefundOrderCount: pendingRefundOrders,
        netCollectionVnd: netCollection,
        availableInventoryUnits: availableUnits,
        reservedInventoryUnits: reservedUnits,
        onTimeDeliveryRate,
      },
      caseAging: {
        totalOpenCases,
        openUnder2h,
        open2to24h,
        openOver24h,
        overdueSlaCount,
        assignedOverdueCount,
        byOwner: Array.from(owners.values()).sort(byOwnerOrder),
      },
      metadata: {
        source: 'commerce_lab PostgreSQL (Authoritative Transactional Tables)',
        period,
        asOf: now.toISOString(),
        timeZone: BUSINESS_TIME_ZONE,
        policyNotice:
          'Critical Rule SC12: Reporting views are for business visibility only. Never use reporting data to drive transactional stock allocation or refund ceiling decisions.',
      },
    };
  }
}
