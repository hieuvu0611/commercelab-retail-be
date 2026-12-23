import { BadRequestException, ConflictException, ForbiddenException, NotFoundException } from '@nestjs/common';
import { MakerCheckerPolicyService } from '../../../common/guards/maker-checker.guard';
import { OrderClient, OrderDetail } from '../../returns-rma/order.client';
import { PaymentClient } from '../../returns-rma/payment.client';
import { ExceptionalRefundsService } from '../exceptional-refunds.service';

class Orders extends OrderClient {
  paymentMethod = 'PREPAID';

  async getOrder(orderId: string): Promise<OrderDetail | undefined> {
    if (orderId !== 'O-1') return undefined;
    return { orderId, customerId: 'cust', status: 'CONFIRMED', paymentMethod: this.paymentMethod, shippingFeeVnd: 0, items: [] };
  }
}

describe('exceptional refunds', () => {
  let orders: Orders;
  let payments: PaymentClient;
  let approvals: MakerCheckerPolicyService;
  let service: ExceptionalRefundsService;

  beforeEach(() => {
    orders = new Orders();
    payments = new PaymentClient();
    payments.setSummary('O-1', { capturedAmount: 700_000, refundedAmount: 0, refundPending: 0 });
    approvals = new MakerCheckerPolicyService();
    service = new ExceptionalRefundsService(undefined as never, payments, approvals, orders);
  });

  const ask = (amountVnd: number) => service.request('O-1', amountVnd, 'Late delivery', 'cskh');
  const approve = (approvalId: string, role = 'SUPPORT_LEAD') => approvals.decideApproval(approvalId, 'approver', role, 'APPROVE');

  it('shows a request as waiting on the order and in the approvals queue', async () => {
    const created = await ask(100_000);

    expect(created).toMatchObject({ orderId: 'O-1', amountVnd: 100_000, status: 'REQUESTED', approvalStatus: 'PENDING' });
    expect(await service.list('O-1')).toEqual([created]);
    expect(await approvals.listApprovals({ status: 'PENDING' })).toMatchObject([
      { requestType: 'EXCEPTION_REFUND', referenceId: created.refundId, amountVnd: 100_000, makerUserId: 'cskh' },
    ]);
  });

  it('adds the order of each exceptional refund to its approval', async () => {
    const created = await ask(100_000);
    const other = await approvals.createApprovalRequest({
      requestType: 'RETURN_REFUND', referenceId: 'RET-1', amountVnd: 600_000, makerUserId: 'cskh', reason: 'r',
    });

    const linked = await service.withOrderIds(await approvals.listApprovals());

    expect(linked.find((item) => item.approvalId === created.approvalId)?.orderId).toBe('O-1');
    expect(linked.find((item) => item.approvalId === other.approvalId)).not.toHaveProperty('orderId');
  });

  it('lets a support lead approve up to 500,000 and only management above it', async () => {
    await expect(approve((await ask(500_000)).approvalId)).resolves.toMatchObject({ status: 'APPROVED' });
    const large = await ask(500_001);
    await expect(approve(large.approvalId)).rejects.toThrow(ForbiddenException);
    await expect(approve(large.approvalId, 'FINANCE_MGR')).resolves.toMatchObject({ status: 'APPROVED' });
  });

  it('refuses to pay before approval', async () => {
    const created = await ask(100_000);

    await expect(service.pay(created.refundId, 'finance')).rejects.toThrow(ForbiddenException);
    expect(payments.getSummary('O-1')).toMatchObject({ refundedAmount: 0, refundPending: 0 });
  });

  it('pays an approved request once and marks it paid and executed', async () => {
    const created = await ask(100_000);
    await approve(created.approvalId);

    const paid = await service.pay(created.refundId, 'finance');

    expect(paid).toMatchObject({ status: 'PAID', paidBy: 'finance', approvalStatus: 'EXECUTED' });
    await expect(service.pay(created.refundId, 'finance')).rejects.toThrow(ConflictException);
    expect(payments.getSummary('O-1')).toMatchObject({ refundedAmount: 100_000, refundPending: 0 });
  });

  it('returns to waiting for payment when the money can no longer be reserved', async () => {
    const created = await ask(100_000);
    await approve(created.approvalId);
    payments.setSummary('O-1', { capturedAmount: 700_000, refundedAmount: 650_000, refundPending: 0 });

    await expect(service.pay(created.refundId, 'finance')).rejects.toThrow(ConflictException);
    expect(await service.list('O-1')).toMatchObject([{ status: 'REQUESTED', approvalStatus: 'APPROVED' }]);
  });

  it('resumes a payment that stopped while paying', async () => {
    const created = await ask(100_000);
    await approve(created.approvalId);
    const payout = jest.spyOn(payments, 'executeRefundPayout').mockRejectedValueOnce(new Error('payment service down'));

    await expect(service.pay(created.refundId, 'finance')).rejects.toThrow('payment service down');
    expect(await service.list('O-1')).toMatchObject([{ status: 'PAYING' }]);
    jest.spyOn(payments, 'reserveRefundCeiling').mockResolvedValue(payments.getSummary('O-1')!);

    await expect(service.pay(created.refundId, 'finance')).resolves.toMatchObject({ status: 'PAID' });
    expect(payout).toHaveBeenLastCalledWith('O-1', 100_000, created.refundId, 'EXCEPTION_REFUND');
  });

  it.each([
    ['more than what remains', 700_001, 'PREPAID', ConflictException],
    ['a counter sale', 100_000, 'POS_CASH', ConflictException],
    ['a replacement order', 100_000, 'EXCHANGE', ConflictException],
    ['a zero amount', 0, 'PREPAID', BadRequestException],
    ['a fraction', 10.5, 'PREPAID', BadRequestException],
  ])('refuses %s with a reason', async (_label, amount, method, error) => {
    orders.paymentMethod = method;

    await expect(ask(amount)).rejects.toThrow(error);
    expect(await service.list('O-1')).toEqual([]);
    expect(await approvals.listApprovals()).toEqual([]);
  });

  it('refuses an order with no captured money, an unknown order and an empty reason', async () => {
    await expect(service.request('O-2', 1, 'why', 'cskh')).rejects.toThrow(NotFoundException);
    await expect(service.request('O-1', 1, '  ', 'cskh')).rejects.toThrow(BadRequestException);
    payments.setSummary('O-1', { capturedAmount: 0, refundedAmount: 0, refundPending: 0 });
    await expect(ask(1)).rejects.toThrow(ConflictException);
  });
});
