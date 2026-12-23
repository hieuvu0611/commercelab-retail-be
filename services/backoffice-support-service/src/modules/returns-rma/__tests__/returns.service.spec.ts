import { BadRequestException, ConflictException, NotFoundException } from '@nestjs/common';
import { ReturnsRmaService } from '../returns.service';
import { PaymentClient } from '../payment.client';
import { MakerCheckerPolicyService } from '../../../common/guards/maker-checker.guard';
import { DatabaseService } from '../../../database/database.service';
import { seedSc01Order } from './sc01-order.fixture';

describe('ReturnsRmaService (P8-T02, B06, I07, SC07)', () => {
  let service: ReturnsRmaService;
  let paymentClient: PaymentClient;
  let makerChecker: MakerCheckerPolicyService;
  let mockDb: any;

  beforeEach(() => {
    mockDb = {
      query: jest.fn().mockResolvedValue({ rows: [], rowCount: 1 }),
      transaction: (work: (client: typeof mockDb) => Promise<unknown>) => work(mockDb),
      ping: jest.fn().mockResolvedValue(true),
    };
    paymentClient = new PaymentClient();
    makerChecker = new MakerCheckerPolicyService(mockDb as DatabaseService);
    service = new ReturnsRmaService(mockDb as DatabaseService, paymentClient, makerChecker);
    seedSc01Order(service, paymentClient);
  });

  const openUnits = (orderId: string, skuId: string): number =>
    service
      .listReturns({ orderId })
      .filter((record) => record.status !== 'REJECTED' && record.status !== 'REFUNDED')
      .flatMap((record) => record.items)
      .filter((item) => item.skuId === skuId)
      .reduce((total, item) => total + item.quantity, 0);

  it('leaves an RMA and its quantity ceiling unchanged when the database transaction fails', async () => {
    await service.ensureHydrated();
    mockDb.query.mockImplementation(async (text: string) => {
      if (text.includes('INSERT INTO support.rma_requests')) throw new Error('write failed');
      return { rows: [], rowCount: 1 };
    });
    const skuId = 'SKU-BALO-BLACK-20L';
    const dto = {
      rmaId: 'RMA-WRITE-FAIL', orderId: 'O-001', reason: 'DEFECTIVE', lines: [{ skuId, quantity: 2 }],
    };
    await expect(service.openRmaRequest(dto)).rejects.toThrow('write failed');
    expect(service.listReturns({ orderId: dto.orderId })).toEqual([]);
    expect(openUnits(dto.orderId, skuId)).toBe(0);
    mockDb.query.mockResolvedValue({ rows: [], rowCount: 1 });
    await expect(service.openRmaRequest(dto)).resolves.toMatchObject({ returnId: dto.rmaId });
    expect(openUnits(dto.orderId, skuId)).toBe(2);
  });

  it('creates an RMA request within 7 days and calculates SC07 refund amount for change of mind (P09)', async () => {
    const res = await service.openRmaRequest({
      orderId: 'O-001',
      reason: 'CHANGED_MIND',
      lines: [{ skuId: 'SKU-BALO-BLACK-20L', quantity: 1 }],
    });

    expect(res.status).toBe('REQUESTED');
    expect(res.items).toHaveLength(1);
    expect(res.items[0].quantity).toBe(1);
    expect(res.items[0].allocatedUnitPaidVnd).toBe(270_000);
    // P09: Change of mind does not refund shipping (30,000)
    expect(res.shippingRefundVnd).toBe(0);
    expect(res.refundableAmountVnd).toBe(270_000);
    expect(res.refund?.amountVnd).toBe(270_000);

    expect(openUnits('O-001', 'SKU-BALO-BLACK-20L')).toBe(1);
  });

  it('rejects duplicate SKU lines before reserving a return ceiling', async () => {
    const line = { skuId: 'SKU-BALO-BLACK-20L', quantity: 2 };
    await expect(service.openRmaRequest({
      orderId: 'O-001', reason: 'DAMAGED', lines: [line, line],
    })).rejects.toThrow(BadRequestException);
    expect(openUnits('O-001', line.skuId)).toBe(0);
  });

  it('strictly enforces I07: rejects return quantity exceeding delivered ceiling', async () => {
    // Ceiling delivered is 2, asking for 3 must fail
    await expect(
      service.openRmaRequest({
        orderId: 'O-001',
        reason: 'CHANGED_MIND',
        lines: [{ skuId: 'SKU-BALO-BLACK-20L', quantity: 3 }],
      }),
    ).rejects.toThrow(ConflictException);

    // First return 2
    await service.openRmaRequest({
      orderId: 'O-001',
      reason: 'CHANGED_MIND',
      lines: [{ skuId: 'SKU-BALO-BLACK-20L', quantity: 2 }],
    });

    // Consecutive return for 1 more must fail because 2 are already open
    await expect(
      service.openRmaRequest({
        orderId: 'O-001',
        reason: 'CHANGED_MIND',
        lines: [{ skuId: 'SKU-BALO-BLACK-20L', quantity: 1 }],
      }),
    ).rejects.toThrow(ConflictException);
  });

  it('strictly rejects return request after 7-day return window has passed', async () => {
    const eightDaysAgo = new Date(Date.now() - 8 * 24 * 3600 * 1000).toISOString();
    service.seedCeiling({
      orderId: 'O-OLD',
      skuId: 'SKU-BALO-BLACK-20L',
      deliveredQty: 1,
      allocatedUnitPaidVnd: 270_000,
      shippingFeeVnd: 30_000,
      deliveredAt: eightDaysAgo,
    });

    await expect(
      service.openRmaRequest({
        orderId: 'O-OLD',
        reason: 'CHANGED_MIND',
        lines: [{ skuId: 'SKU-BALO-BLACK-20L', quantity: 1 }],
      }),
    ).rejects.toThrow(ConflictException);
  });

  it('refunds shipping fee under P11 when full order is returned due to seller error', async () => {
    const res = await service.openRmaRequest({
      orderId: 'O-001',
      reason: 'DEFECTIVE',
      lines: [
        { skuId: 'SKU-BALO-BLACK-20L', quantity: 2 },
        { skuId: 'SKU-BOTTLE-BLUE-500ML', quantity: 1 },
      ],
    });

    // Goods: 2*270,000 + 1*90,000 = 630,000. Shipping: 30,000. Total = 660,000 VND
    expect(res.shippingRefundVnd).toBe(0);
    expect(res.refundableAmountVnd).toBe(630_000);
    await service.receiveRma(res.returnId, 'wh-staff');
    await service.submitQcResult(
      res.returnId,
      res.items.map((item) => ({ skuId: item.skuId, passedQuantity: item.quantity, failedQuantity: 0 })),
      'qc-staff',
    );
    mockDb.getPool = () => null;
    const decided = await service.decideRefund(
      res.returnId,
      { lines: res.items.map((item) => ({ skuId: item.skuId, acceptedQuantity: item.quantity })), sellerFault: true },
      'support',
    );
    expect(decided.shippingRefundVnd).toBe(30_000);
    expect(decided.refundableAmountVnd).toBe(660_000);
  });

  it('releases returnOpenQty when support rejects return request', async () => {
    const rma = await service.openRmaRequest({
      orderId: 'O-001',
      reason: 'CHANGED_MIND',
      lines: [{ skuId: 'SKU-BALO-BLACK-20L', quantity: 1 }],
    });

    expect(openUnits('O-001', 'SKU-BALO-BLACK-20L')).toBe(1);

    const rejected = await service.rejectReturn(rma.returnId, 'Customer cancelled', 'support-user');
    expect(rejected.status).toBe('REJECTED');
    expect(openUnits('O-001', 'SKU-BALO-BLACK-20L')).toBe(0);
  });

  it('handles warehouse receive and QC inspection workflow (SC07)', async () => {
    const rma = await service.openRmaRequest({
      orderId: 'O-001',
      reason: 'CHANGED_MIND',
      lines: [{ skuId: 'SKU-BALO-BLACK-20L', quantity: 1 }],
    });

    // 1. Warehouse receives package
    const received = await service.receiveRma(rma.returnId, 'wh-staff-1');
    expect(received.status).toBe('RECEIVED');
    expect(received.items[0].receivedQuantity).toBe(1);

    // Unbalanced QC must fail validation
    await expect(
      service.submitQcResult(
        rma.returnId,
        [{ skuId: 'SKU-BALO-BLACK-20L', passedQuantity: 2, failedQuantity: 0 }],
        'qc-staff-1',
      ),
    ).rejects.toThrow(BadRequestException);

    // 2. Warehouse QC inspects and passes
    const qcPassed = await service.submitQcResult(
      rma.returnId,
      [{ skuId: 'SKU-BALO-BLACK-20L', passedQuantity: 1, failedQuantity: 0 }],
      'qc-staff-1',
    );
    expect(qcPassed.status).toBe('QC_PASSED');
    expect(qcPassed.items[0].qcPassedQuantity).toBe(1);
    expect(qcPassed.items[0].qcFailedQuantity).toBe(0);
  });

  it('hydrates delivered multi-parcel order ceilings dynamically from order and fulfillment services', async () => {
    const prevOrderUrl = process.env.ORDER_SERVICE_URL;
    const prevFulfillmentUrl = process.env.FULFILLMENT_SERVICE_URL;
    const prevFetch = global.fetch;
    const prevInternalToken = process.env.INTERNAL_SERVICE_TOKEN;
    process.env.INTERNAL_SERVICE_TOKEN = "test-internal-token";
    process.env.ORDER_SERVICE_URL = 'http://orders.test:8083';
    process.env.FULFILLMENT_SERVICE_URL = 'http://fulfillment.test:8085';

    const nowIso = new Date().toISOString();
    global.fetch = jest.fn(async (url: any) => {
      const target = String(url);
      if (target.includes('/api/v1/shipments/internal/orders/O-REAL-2P')) {
        return Response.json({ data: [
          { warehouseId: 'WH-HCM-01', deliveredAt: nowIso, items: [
            { skuId: 'SKU-CAMPUS-BACKPACK-BLACK-20L', deliveredQuantity: 3 },
            { skuId: 'SKU-COMMUTER-BACKPACK-GREY-28L', deliveredQuantity: 1 },
          ] },
          { warehouseId: 'WH-HN-01', deliveredAt: nowIso, items: [
            { skuId: 'SKU-COMMUTER-BACKPACK-GREY-28L', deliveredQuantity: 1 },
          ] },
        ] });
      }
      return new Response(
        JSON.stringify({
          data: {
            orderId: 'O-REAL-2P',
            customerId: 'user-lan',
            shippingFeeVnd: 0,
            totalPayableVnd: 1_163_750,
            payment: { capturedAmountVnd: 1_163_750 },
            items: [
              { skuId: 'SKU-CAMPUS-BACKPACK-BLACK-20L', skuName: 'Campus', quantity: 3, allocatedUnitPaidVnd: 242_060 },
              { skuId: 'SKU-COMMUTER-BACKPACK-GREY-28L', skuName: 'Commuter', quantity: 2, allocatedUnitPaidVnd: 437_570 },
            ],
          },
        }),
        { status: 200 },
      );
    }) as any;

    try {
      const rma = await service.openRmaRequest(
        {
          orderId: 'O-REAL-2P',
          reason: 'DAMAGED',
          lines: [{ skuId: 'SKU-COMMUTER-BACKPACK-GREY-28L', quantity: 1 }],
          notes: 'Handle snapped on arrival',
        },
        'user-lan',
        'Bearer test-jwt',
      );
      expect(rma.status).toBe('REQUESTED');
      expect(rma.warehouseId).toBe('WH-HCM-01');
      const second = await service.openRmaRequest({
        orderId: 'O-REAL-2P', reason: 'DAMAGED',
        lines: [{ skuId: 'SKU-COMMUTER-BACKPACK-GREY-28L', quantity: 1 }],
      }, 'user-lan', 'Bearer test-jwt');
      expect(second.warehouseId).toBe('WH-HN-01');
      expect(rma.customerNote).toBe('Handle snapped on arrival');
      expect(rma.refundableAmountVnd).toBe(437_570);
      expect(rma.shippingRefundVnd).toBe(0);
      expect(paymentClient.getSummary('O-REAL-2P')?.capturedAmount).toBe(1_163_750);
    } finally {
      global.fetch = prevFetch;
      if (prevInternalToken === undefined) delete process.env.INTERNAL_SERVICE_TOKEN;
      else process.env.INTERNAL_SERVICE_TOKEN = prevInternalToken;
      if (prevOrderUrl === undefined) delete process.env.ORDER_SERVICE_URL;
      else process.env.ORDER_SERVICE_URL = prevOrderUrl;
      if (prevFulfillmentUrl === undefined) delete process.env.FULFILLMENT_SERVICE_URL;
      else process.env.FULFILLMENT_SERVICE_URL = prevFulfillmentUrl;
    }
  });

  it('saves a paid refund even when a slower read put an older status back in the cache', async () => {
    const previousUrl = process.env.DATABASE_URL_SUPPORT;
    process.env.DATABASE_URL_SUPPORT = 'postgres://unit-test';
    try {
      const rma = await service.openRmaRequest({
        orderId: 'O-001',
        reason: 'CHANGED_MIND',
        lines: [{ skuId: 'SKU-BALO-BLACK-20L', quantity: 1 }],
      });
      await service.receiveRma(rma.returnId, 'wh-staff');
      await service.submitQcResult(rma.returnId, [{ skuId: 'SKU-BALO-BLACK-20L', passedQuantity: 1, failedQuantity: 0 }], 'qc-staff');
      const inspected = service.getReturn(rma.returnId);
      mockDb.query.mockImplementation(async (text: string) => ({
        rows: text.includes('FOR UPDATE') ? [{ status: inspected.status, decided_at: null, linked_order_id: null }] : [],
        rowCount: 1,
      }));
      await service.decideRefund(rma.returnId, { lines: [{ skuId: 'SKU-BALO-BLACK-20L', acceptedQuantity: 1 }], sellerFault: false }, 'support');
      const stale = structuredClone(service.getReturn(rma.returnId));
      const payout = paymentClient.executeRefundPayout.bind(paymentClient);
      jest.spyOn(paymentClient, 'executeRefundPayout').mockImplementationOnce(async (orderId, amountVnd, referenceId) => {
        service.updateRecord(stale);
        return payout(orderId, amountVnd, referenceId);
      });

      await expect(service.disburseRefund(rma.returnId, 'finance-lead')).resolves.toMatchObject({ status: 'REFUNDED' });
    } finally {
      if (previousUrl === undefined) delete process.env.DATABASE_URL_SUPPORT;
      else process.env.DATABASE_URL_SUPPORT = previousUrl;
    }
  });
});

