import { ServiceUnavailableException } from '@nestjs/common';
import { ExceptionCasesService } from '../../exception-cases/exception-cases.service';
import { ManagementMetricsService } from '../management-metrics.service';

describe('ManagementMetricsService (P11-T05, SC12)', () => {
  let service: ManagementMetricsService;
  let exceptionCases: ExceptionCasesService;

  beforeEach(() => {
    exceptionCases = new ExceptionCasesService();
    service = new ManagementMetricsService(undefined, exceptionCases);
  });

  it('calculates confirmation rate and financial collections (gross - refund = net)', async () => {
    const metrics = await service.getMetrics('TODAY');

    expect(metrics.overview).toBeDefined();
    expect(metrics.overview.confirmationRate).toBeGreaterThan(0);
    expect(metrics.overview.grossCollectedVnd).toBeGreaterThan(0);
    expect(metrics.overview.totalRefundedVnd).toBeGreaterThan(0);
    expect(metrics.overview.netCollectionVnd).toBe(
      metrics.overview.grossCollectedVnd - metrics.overview.totalRefundedVnd,
    );
  });

  it('aggregates exception case aging and 30-min SLA alerts', async () => {
    const metrics = await service.getMetrics('TODAY');

    expect(metrics.caseAging).toBeDefined();
    expect(metrics.caseAging.totalOpenCases).toBeGreaterThanOrEqual(1);
    expect(metrics.caseAging.openUnder2h).toBeGreaterThanOrEqual(0);
  });

  it('includes SC12 metadata banner warning that reports never drive transactional limits', async () => {
    const metrics = await service.getMetrics('TODAY');

    expect(metrics.metadata).toBeDefined();
    expect(metrics.metadata.policyNotice).toContain('Critical Rule SC12');
    expect(metrics.metadata.source).toContain('PostgreSQL');
  });

  it('aggregates period metrics including zero totals over HTTP without cross-schema SQL', async () => {
    const environment = jest.replaceProperty(process, 'env', {
      ...process.env,
      ORDER_SERVICE_URL: 'http://orders',
      PAYMENT_SERVICE_URL: 'http://payments',
      FULFILLMENT_SERVICE_URL: 'http://fulfillment',
      INVENTORY_SERVICE_URL: 'http://inventory',
      INTERNAL_SERVICE_TOKEN: 'test-token',
    });
    const upstream = jest.spyOn(globalThis, 'fetch').mockImplementation(async (url) => {
      const address = new URL(String(url));
      const data = {
        orders: { totalOrders: 0, confirmedOrders: 0 },
        payments: { grossCollectedVnd: 0, totalRefundedVnd: 0, pendingRefundsVnd: 0, pendingRefundOrderCount: 0 },
        fulfillment: { dueCount: 0, onTimeCount: 0 },
        inventory: [{ availableQty: 15, reservedQty: 2 }],
      }[address.hostname];
      return new Response(JSON.stringify({ data }));
    });
    const mockDb: any = { query: jest.fn() };
    try {
      const result = await new ManagementMetricsService(mockDb, exceptionCases).getMetrics('TODAY');
      expect(result.overview.grossCollectedVnd).toBe(0);
      expect(result.overview.totalRefundedVnd).toBe(0);
      expect(result.overview.netCollectionVnd).toBe(0);
      expect(result.overview.availableInventoryUnits).toBe(15);
      expect(result.overview.reservedInventoryUnits).toBe(2);
      expect(mockDb.query).not.toHaveBeenCalled();
    } finally {
      upstream.mockRestore();
      environment.restore();
    }
  });

  describe('figures from the owning services', () => {
    async function metricsFrom(upstreams: Record<string, unknown>, period: string) {
      const environment = jest.replaceProperty(process, 'env', {
        ...process.env,
        ORDER_SERVICE_URL: 'http://orders',
        PAYMENT_SERVICE_URL: 'http://payments',
        FULFILLMENT_SERVICE_URL: 'http://fulfillment',
        INVENTORY_SERVICE_URL: '',
        INTERNAL_SERVICE_TOKEN: 'test-token',
      });
      const requested: string[] = [];
      const upstream = jest.spyOn(globalThis, 'fetch').mockImplementation(async (url) => {
        const address = new URL(String(url));
        requested.push(`${address.hostname}${address.pathname}${address.search}`);
        return new Response(JSON.stringify({ data: upstreams[address.hostname] }));
      });
      try {
        return { metrics: await service.getMetrics(period), requested };
      } finally {
        upstream.mockRestore();
        environment.restore();
      }
    }

    const upstreams = {
      orders: { totalOrders: 25_000, confirmedOrders: 20_000 },
      payments: {
        grossCollectedVnd: 690_000,
        totalRefundedVnd: 270_000,
        pendingRefundsVnd: 120_000,
        pendingRefundOrderCount: 2,
      },
      fulfillment: { dueCount: 12_000, onTimeCount: 4_000 },
    };

    it('reads one aggregate per source so no row cap can cut the totals', async () => {
      const { metrics, requested } = await metricsFrom(upstreams, '7D');

      expect(requested.sort()).toEqual([
        'fulfillment/api/v1/shipments/internal/metrics?period=7D',
        'orders/api/v1/orders/internal/metrics?period=7D',
        'payments/api/v1/payments/internal/metrics?period=7D',
      ]);
      expect(metrics.overview).toMatchObject({
        totalOrders: 25_000,
        confirmedOrders: 20_000,
        confirmationRate: 80,
        pendingRefundsVnd: 120_000,
        pendingRefundOrderCount: 2,
        netCollectionVnd: 420_000,
        onTimeDeliveryRate: 33.3,
      });
      expect(metrics.metadata.timeZone).toBe('Asia/Ho_Chi_Minh');
    });

    it('has no rate when there is no order and no parcel due', async () => {
      const { metrics } = await metricsFrom(
        {
          ...upstreams,
          orders: { totalOrders: 0, confirmedOrders: 0 },
          fulfillment: { dueCount: 0, onTimeCount: 0 },
        },
        'TODAY',
      );

      expect(metrics.overview.confirmationRate).toBeNull();
      expect(metrics.overview.onTimeDeliveryRate).toBeNull();
    });

    it('refuses to report zero when an owning service answers without figures', async () => {
      await expect(metricsFrom({ ...upstreams, orders: [] }, 'TODAY')).rejects.toThrow(
        'Upstream order metrics unavailable',
      );
    });
  });

  it('counts open cases by owner, including unassigned, with overdue for both', async () => {
    const hour = 3600 * 1000;
    const at = (offset: number) => new Date(Date.now() + offset).toISOString();
    const open = (ownerId: string | null, slaOffset: number, actionOffset: number) => ({
      status: ownerId ? 'ASSIGNED_IN_PROGRESS' : 'OPEN_UNASSIGNED',
      ownerId,
      createdAt: at(-hour),
      slaFirstAssignDueAt: at(slaOffset),
      nextActionDeadline: at(actionOffset),
    });
    jest.spyOn(exceptionCases, 'listCases').mockResolvedValue([
      open(null, -hour, hour),
      open(null, hour, hour),
      open('finance-an', -hour, -hour),
      open('finance-an', -hour, hour),
      open('ops-binh', -hour, hour),
      { ...open('ops-binh', -hour, -hour), status: 'RESOLVED_WITH_EVIDENCE' },
    ] as Awaited<ReturnType<ExceptionCasesService['listCases']>>);

    const { caseAging } = await service.getMetrics('TODAY');

    expect(caseAging.totalOpenCases).toBe(5);
    expect(caseAging.overdueSlaCount).toBe(1);
    expect(caseAging.assignedOverdueCount).toBe(1);
    expect(caseAging.byOwner).toEqual([
      { ownerId: null, openCount: 2, overdueCount: 1 },
      { ownerId: 'finance-an', openCount: 2, overdueCount: 1 },
      { ownerId: 'ops-binh', openCount: 1, overdueCount: 0 },
    ]);
  });

  it('rejects missing service URLs with 503 instead of querying orders/payments schemas directly', async () => {
    const environment = jest.replaceProperty(process, 'env', {
      ...process.env,
      ORDER_SERVICE_URL: '',
      PAYMENT_SERVICE_URL: '',
    });
    const mockDb: any = { query: jest.fn() };
    try {
      await expect(new ManagementMetricsService(mockDb, exceptionCases).getMetrics('7D')).rejects.toThrow(
        ServiceUnavailableException,
      );
      expect(mockDb.query).not.toHaveBeenCalled();
    } finally {
      environment.restore();
    }
  });

  it('surfaces 503 ServiceUnavailableException when an upstream HTTP dependency fails or is unreachable', async () => {
    const environment = jest.replaceProperty(process, 'env', {
      ...process.env,
      ORDER_SERVICE_URL: 'http://orders',
      PAYMENT_SERVICE_URL: 'http://payments',
      FULFILLMENT_SERVICE_URL: '',
      INVENTORY_SERVICE_URL: '',
      INTERNAL_SERVICE_TOKEN: 'test-token',
    });
    const upstream = jest.spyOn(globalThis, 'fetch').mockImplementation(async (url) => {
      if (String(url).includes('payments')) {
        throw new Error('connect ECONNREFUSED 127.0.0.1:8084');
      }
      return new Response(JSON.stringify({ data: [] }));
    });
    try {
      await expect(service.getMetrics('TODAY')).rejects.toThrow('Upstream payment metrics unavailable');
      await expect(service.getMetrics('TODAY')).rejects.not.toThrow('127.0.0.1');
    } finally {
      upstream.mockRestore();
      environment.restore();
    }
  });
});
