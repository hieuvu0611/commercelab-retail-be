import { ConflictException } from '@nestjs/common';
import { ReturnsRmaService } from '../returns.service';
import { PaymentClient } from '../payment.client';
import { MakerCheckerPolicyService } from '../../../common/guards/maker-checker.guard';
import { DatabaseService } from '../../../database/database.service';
import { seedSc01Order } from './sc01-order.fixture';

describe('Exchange Orders (P8-T06, B06)', () => {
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

  it('links a new exchange order without mutating old order lines (B06)', async () => {
    const rma = await service.openRmaRequest({
      orderId: 'O-001',
      reason: 'DEFECTIVE',
      lines: [{ skuId: 'SKU-BALO-BLACK-20L', quantity: 1 }],
      isExchange: true,
    });

    await expect(service.createLinkedExchangeOrder(rma.returnId)).rejects.toThrow(ConflictException);
    await service.receiveRma(rma.returnId, 'wh-staff');
    await expect(service.createLinkedExchangeOrder(rma.returnId)).rejects.toThrow(ConflictException);
    await service.submitQcResult(
      rma.returnId,
      [{ skuId: 'SKU-BALO-BLACK-20L', passedQuantity: 1, failedQuantity: 0 }],
      'qc-staff',
    );

    const exchanged = await service.createLinkedExchangeOrder(
      rma.returnId,
      'SKU-BALO-RED-20L',
      'support-agent',
    );

    expect(exchanged.isExchange).toBe(true);
    expect(exchanged.linkedOrderId).toBe(`O-EXCH-${rma.returnId}`);
    expect(exchanged.items[0].skuId).toBe('SKU-BALO-BLACK-20L'); // original SKU unchanged
    expect(mockDb.query).toHaveBeenCalledWith(
      expect.stringContaining('INSERT INTO support.rma_timeline'),
      expect.arrayContaining([rma.returnId, expect.stringContaining('Linked exchange order')]),
    );

    // Repeated call throws ConflictException
    await expect(
      service.createLinkedExchangeOrder(rma.returnId, 'SKU-BALO-RED-20L', 'support-agent'),
    ).rejects.toThrow(ConflictException);
  });

  it('can neither refund nor reject a return that was exchanged', async () => {
    const rma = await service.openRmaRequest({
      orderId: 'O-001',
      reason: 'DEFECTIVE',
      lines: [{ skuId: 'SKU-BALO-BLACK-20L', quantity: 1 }],
      isExchange: true,
    });
    await service.receiveRma(rma.returnId, 'wh-staff');
    await service.submitQcResult(rma.returnId, [{ skuId: 'SKU-BALO-BLACK-20L', passedQuantity: 1, failedQuantity: 0 }], 'qc-staff');
    await service.createLinkedExchangeOrder(rma.returnId);
    const reserve = jest.spyOn(paymentClient, 'reserveRefundCeiling');

    await expect(service.disburseRefund(rma.returnId, 'finance-lead')).rejects.toThrow(/linked to exchange order/);
    await expect(Promise.resolve().then(() => service.rejectReturn(rma.returnId, 'no', 'support'))).rejects.toThrow(
      /linked to exchange order/,
    );
    expect(reserve).not.toHaveBeenCalled();
    expect(service.getReturn(rma.returnId).status).toBe('QC_PASSED');
  });

  it('returns to QC passed when the refund amount cannot be reserved', async () => {
    const rma = await service.openRmaRequest({
      orderId: 'O-001',
      reason: 'CHANGED_MIND',
      lines: [{ skuId: 'SKU-BALO-BLACK-20L', quantity: 1 }],
    });
    await service.receiveRma(rma.returnId, 'wh-staff');
    await service.submitQcResult(rma.returnId, [{ skuId: 'SKU-BALO-BLACK-20L', passedQuantity: 1, failedQuantity: 0 }], 'qc-staff');
    jest.spyOn(paymentClient, 'reserveRefundCeiling').mockRejectedValueOnce(new ConflictException('above the ceiling'));

    await expect(service.disburseRefund(rma.returnId, 'finance-lead')).rejects.toThrow('above the ceiling');
    expect(service.getReturn(rma.returnId).status).toBe('QC_PASSED');
  });
});
