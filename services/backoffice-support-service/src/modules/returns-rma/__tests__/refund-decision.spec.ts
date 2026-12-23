import { BadRequestException, ConflictException } from '@nestjs/common';
import { OrderLineCeiling, ReturnsRmaService } from '../returns.service';
import { PaymentClient } from '../payment.client';
import { MakerCheckerPolicyService } from '../../../common/guards/maker-checker.guard';
import { DatabaseService } from '../../../database/database.service';

const skuId = 'SKU-BALO-BLACK-20L';

function line(orderId: string, overrides: Partial<OrderLineCeiling> = {}): OrderLineCeiling {
  return {
    orderId,
    skuId,
    deliveredQty: 2,
    allocatedUnitPaidVnd: 100,
    lineQuantity: 2,
    lineNetVnd: 201,
    shippingFeeVnd: 30_000,
    deliveredAt: new Date().toISOString(),
    ...overrides,
  };
}

async function inspected(
  service: ReturnsRmaService,
  rmaId: string,
  orderId: string,
  quantity: number,
  passedQuantity = quantity,
  parcelWarehouse?: string,
): Promise<string> {
  await service.openRmaRequest({ rmaId, orderId, reason: 'CHANGED_MIND', lines: [{ skuId, quantity }] });
  if (parcelWarehouse) expect(service.getReturn(rmaId).warehouseId).toBe(parcelWarehouse);
  await service.receiveRma(rmaId, 'warehouse');
  await service.submitQcResult(rmaId, [{ skuId, passedQuantity, failedQuantity: quantity - passedQuantity }], 'quality');
  return rmaId;
}

const accept = (service: ReturnsRmaService, rmaId: string, acceptedQuantity: number, sellerFault = false, note = '') =>
  service.decideRefund(rmaId, { lines: [{ skuId, acceptedQuantity }], sellerFault, note }, 'support');

describe('refund decision', () => {
  let payments: PaymentClient;
  let service: ReturnsRmaService;

  beforeEach(() => {
    payments = new PaymentClient();
    service = new ReturnsRmaService(
      new DatabaseService(),
      payments,
      new MakerCheckerPolicyService(),
    );
  });

  it('refunds the whole line net when both units come back together', async () => {
    service.seedCeiling(line('O-TOGETHER'));
    await inspected(service, 'R-1', 'O-TOGETHER', 2);
    await expect(accept(service, 'R-1', 2)).resolves.toMatchObject({ refundableAmountVnd: 201, sellerFault: false });
  });

  it('gives the rounding remainder to the last unit of the line', async () => {
    service.seedCeiling(line('O-SPLIT-UNITS'));
    await inspected(service, 'R-1', 'O-SPLIT-UNITS', 1);
    await expect(accept(service, 'R-1', 1)).resolves.toMatchObject({ refundableAmountVnd: 100 });
    await inspected(service, 'R-2', 'O-SPLIT-UNITS', 1);
    await expect(accept(service, 'R-2', 1)).resolves.toMatchObject({ refundableAmountVnd: 101 });
  });

  it('refunds shipping once, on the decision that completes a seller-fault order', async () => {
    for (const warehouseId of ['WH-HCM-01', 'WH-HN-01']) {
      service.seedCeiling(line('O-TWO', { warehouseId, deliveredQty: 1 }));
    }
    await inspected(service, 'R-1', 'O-TWO', 1, 1, 'WH-HCM-01');
    await expect(accept(service, 'R-1', 1, true)).resolves.toMatchObject({ shippingRefundVnd: 0, refundableAmountVnd: 100 });
    await inspected(service, 'R-2', 'O-TWO', 1, 1, 'WH-HN-01');
    await expect(accept(service, 'R-2', 1, true)).resolves.toMatchObject({
      shippingRefundVnd: 30_000,
      refundableAmountVnd: 30_101,
    });
  });

  it('accepts failed units only when the seller was at fault', async () => {
    service.seedCeiling(line('O-FAILED'));
    await inspected(service, 'R-1', 'O-FAILED', 2, 1);
    await expect(accept(service, 'R-1', 2)).rejects.toThrow(
      new BadRequestException('Accept more than the passed units only when the seller was at fault'),
    );
    await expect(accept(service, 'R-1', 2, true)).resolves.toMatchObject({
      refundableAmountVnd: 30_201,
      items: [{ acceptedQuantity: 2, qcPassedQuantity: 1, qcFailedQuantity: 1 }],
    });
  });

  it('rejects a return with nothing accepted and frees its units', async () => {
    service.seedCeiling(line('O-ZERO'));
    await inspected(service, 'R-1', 'O-ZERO', 2, 0);
    await expect(accept(service, 'R-1', 0, false, 'Damaged by use')).resolves.toMatchObject({
      status: 'REJECTED',
      rejectionNote: 'Damaged by use',
      refundableAmountVnd: 0,
      refund: null,
    });
    await expect(inspected(service, 'R-2', 'O-ZERO', 2)).resolves.toBe('R-2');
  });

  it('pays nothing before a decision and keeps a decision final', async () => {
    service.seedCeiling(line('O-FINAL'));
    payments.setSummary('O-FINAL', { capturedAmount: 30_201, refundedAmount: 0, refundPending: 0 });
    await inspected(service, 'R-1', 'O-FINAL', 1);
    await expect(service.disburseRefund('R-1', 'finance')).rejects.toThrow(ConflictException);
    await accept(service, 'R-1', 1);
    await expect(accept(service, 'R-1', 0)).rejects.toThrow(ConflictException);
    await expect(service.rejectReturn('R-1', 'no', 'support')).rejects.toThrow(ConflictException);
    await expect(service.disburseRefund('R-1', 'finance')).resolves.toMatchObject({
      status: 'REFUNDED',
      refund: { amountVnd: 100 },
    });
  });

  it('refuses a decision that does not list each returned SKU once', async () => {
    service.seedCeiling(line('O-LINES'));
    await inspected(service, 'R-1', 'O-LINES', 1);
    await expect(service.decideRefund('R-1', { lines: [], sellerFault: false }, 'support')).rejects.toThrow(
      BadRequestException,
    );
  });
});

const onPostgres = process.env.DATABASE_URL_SUPPORT ? describe : describe.skip;

onPostgres('refund decisions on two copies of the service', () => {
  let databases: DatabaseService[];
  let first: ReturnsRmaService;
  let second: ReturnsRmaService;
  let orderId: string;

  beforeEach(() => {
    orderId = `O-SHIP-${Date.now()}`;
    databases = [new DatabaseService(), new DatabaseService()];
    [first, second] = databases.map((database) => {
      database.onModuleInit();
      const service = new ReturnsRmaService(database, new PaymentClient(), new MakerCheckerPolicyService(database));
      for (const warehouseId of ['WH-HCM-01', 'WH-HN-01']) {
        service.seedCeiling(line(orderId, { warehouseId, deliveredQty: 1 }));
      }
      return service;
    });
  });

  afterEach(async () => {
    await databases[0].query('DELETE FROM support.rma_requests WHERE order_id = $1', [orderId]);
    await databases[0].query('DELETE FROM support.order_line_return_ceilings WHERE order_id = $1', [orderId]);
    await Promise.all(databases.map((database) => database.onModuleDestroy()));
  });

  it('refunds shipping exactly once when both decisions arrive together', async () => {
    await inspected(first, `${orderId}-A`, orderId, 1);
    await inspected(first, `${orderId}-B`, orderId, 1);
    await second.ensureHydrated();

    const decisions = await Promise.all([
      accept(first, `${orderId}-A`, 1, true),
      accept(second, `${orderId}-B`, 1, true),
    ]);

    expect(decisions.map((decision) => decision.shippingRefundVnd).sort((a, b) => a - b)).toEqual([0, 30_000]);
    expect(decisions.reduce((total, decision) => total + decision.refundableAmountVnd, 0)).toBe(30_201);
  });
});
