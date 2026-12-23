import { ConflictException, ForbiddenException } from '@nestjs/common';
import { ReturnsRmaService } from '../returns.service';
import { PaymentClient } from '../payment.client';
import { MakerCheckerPolicyService } from '../../../common/guards/maker-checker.guard';
import { DatabaseService } from '../../../database/database.service';
import { seedSc01Order } from './sc01-order.fixture';

describe('Shipping Refund Rules & Approval Thresholds (P8-T05, P09, P11, P10)', () => {
  let service: ReturnsRmaService;
  let paymentClient: PaymentClient;
  let makerChecker: MakerCheckerPolicyService;
  let mockDb: any;

  beforeEach(() => {
    mockDb = {
      query: jest.fn().mockResolvedValue({ rows: [], rowCount: 1 }),
      transaction: (work: (client: typeof mockDb) => Promise<unknown>) => work(mockDb),
      ping: jest.fn().mockResolvedValue(true),
      getPool: () => null,
    };
    paymentClient = new PaymentClient();
    makerChecker = new MakerCheckerPolicyService();
    service = new ReturnsRmaService(mockDb as DatabaseService, paymentClient, makerChecker);
    seedSc01Order(service, paymentClient);
  });

  it('allows direct refund disbursement <= 500,000 VND without secondary approval', async () => {
    // Return 1 backpack: 270,000 VND (<= 500k)
    const rma = await service.openRmaRequest({
      orderId: 'O-001',
      reason: 'CHANGED_MIND',
      lines: [{ skuId: 'SKU-BALO-BLACK-20L', quantity: 1 }],
    });

    await service.receiveRma(rma.returnId, 'wh-staff');
    await service.submitQcResult(
      rma.returnId,
      [{ skuId: 'SKU-BALO-BLACK-20L', passedQuantity: 1, failedQuantity: 0 }],
      'qc-staff',
    );
    await service.decideRefund(rma.returnId, { lines: [{ skuId: 'SKU-BALO-BLACK-20L', acceptedQuantity: 1 }], sellerFault: false }, 'support');

    const refunded = await service.disburseRefund(rma.returnId, 'support-lead');
    expect(refunded.status).toBe('REFUNDED');
    expect(refunded.refund?.amountVnd).toBe(270_000);
  });

  it('blocks direct refund > 500,000 VND until Maker-Checker is approved (P10)', async () => {
    // Return 2 backpacks: 2 * 270,000 = 540,000 VND (> 500k)
    const rma = await service.openRmaRequest({
      orderId: 'O-001',
      reason: 'CHANGED_MIND',
      lines: [{ skuId: 'SKU-BALO-BLACK-20L', quantity: 2 }],
    });

    await service.receiveRma(rma.returnId, 'wh-staff');
    await service.submitQcResult(
      rma.returnId,
      [{ skuId: 'SKU-BALO-BLACK-20L', passedQuantity: 2, failedQuantity: 0 }],
      'qc-staff',
    );
    await service.decideRefund(rma.returnId, { lines: [{ skuId: 'SKU-BALO-BLACK-20L', acceptedQuantity: 2 }], sellerFault: false }, 'support');

    // 1. Direct disbursement without approval must be forbidden
    await expect(service.disburseRefund(rma.returnId, 'support-agent')).rejects.toThrow(
      ForbiddenException,
    );

    // 2. Request approval
    const approval = await service.requestRefundApproval(
      rma.returnId,
      'support-agent',
      'Refund 2 units',
    );
    expect(approval.status).toBe('PENDING');

    // 3. Maker cannot approve their own request (Maker != Checker, P10)
    await expect(
      makerChecker.decideApproval(
        approval.approvalId,
        'support-agent',
        'ADMIN',
        'APPROVE',
      ),
    ).rejects.toThrow(ForbiddenException);

    // 4. Authorized manager approves
    await makerChecker.decideApproval(
      approval.approvalId,
      'manager-ops',
      'OPS_MGR',
      'APPROVE',
    );
    expect((await makerChecker.getApproval(approval.approvalId))?.status).toBe('APPROVED');

    // 5. Now refund disbursement succeeds
    const refunded = await service.disburseRefund(rma.returnId, 'finance-agent');
    expect(refunded.status).toBe('REFUNDED');
    expect(refunded.refund?.amountVnd).toBe(540_000);
    expect((await makerChecker.getApproval(approval.approvalId))?.status).toBe('EXECUTED');
  });

  async function decidedReturn(quantity: number) {
    const rma = await service.openRmaRequest({
      orderId: 'O-001',
      reason: 'CHANGED_MIND',
      lines: [{ skuId: 'SKU-BALO-BLACK-20L', quantity }],
    });
    await service.receiveRma(rma.returnId, 'wh-staff');
    await service.submitQcResult(
      rma.returnId,
      [{ skuId: 'SKU-BALO-BLACK-20L', passedQuantity: quantity, failedQuantity: 0 }],
      'qc-staff',
    );
    await service.decideRefund(rma.returnId, { lines: [{ skuId: 'SKU-BALO-BLACK-20L', acceptedQuantity: quantity }], sellerFault: false }, 'support');
    return rma.returnId;
  }

  it.each([
    ['another type', 'EXCEPTION_REFUND' as const, 540_000],
    ['another amount', 'RETURN_REFUND' as const, 600_000],
  ])('refuses to pay with an approval of %s', async (_label, requestType, amountVnd) => {
    const returnId = await decidedReturn(2);
    const approval = await makerChecker.createApprovalRequest({
      requestType, referenceId: returnId, amountVnd, makerUserId: 'support', reason: 'r',
    });
    await makerChecker.decideApproval(approval.approvalId, 'manager-ops', 'OPS_MGR', 'APPROVE');

    await expect(service.disburseRefund(returnId, 'finance')).rejects.toThrow(ForbiddenException);
  });

  it('refuses to raise an approval for a refund that does not need one or has no decision', async () => {
    const small = await decidedReturn(1);
    await expect(service.requestRefundApproval(small, 'support')).rejects.toThrow(ConflictException);
    const open = await service.openRmaRequest({
      orderId: 'O-001', reason: 'CHANGED_MIND', lines: [{ skuId: 'SKU-BALO-BLACK-20L', quantity: 1 }],
    });
    await expect(service.requestRefundApproval(open.returnId, 'support')).rejects.toThrow(ConflictException);
  });
});
