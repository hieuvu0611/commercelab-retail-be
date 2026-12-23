import { MakerCheckerPolicyService } from '../../../common/guards/maker-checker.guard';
import { DatabaseService } from '../../../database/database.service';
import { OrderClient, OrderDetail } from '../../returns-rma/order.client';
import { PaymentClient } from '../../returns-rma/payment.client';
import { ExceptionalRefundsService } from '../exceptional-refunds.service';

const onPostgres = process.env.DATABASE_URL_SUPPORT ? describe : describe.skip;

class Orders extends OrderClient {
  async getOrder(orderId: string): Promise<OrderDetail> {
    return { orderId, customerId: 'cust', status: 'CONFIRMED', paymentMethod: 'PREPAID', shippingFeeVnd: 0, items: [] };
  }
}

onPostgres('exceptional refunds against Postgres', () => {
  const orderId = `IT-${Date.now()}`;
  let database: DatabaseService;
  let approvals: MakerCheckerPolicyService;
  let service: ExceptionalRefundsService;

  beforeAll(() => {
    database = new DatabaseService();
    database.onModuleInit();
    approvals = new MakerCheckerPolicyService(database);
    const payments = new PaymentClient();
    payments.setSummary(orderId, { capturedAmount: 700_000, refundedAmount: 0, refundPending: 0 });
    service = new ExceptionalRefundsService(database, payments, approvals, new Orders());
  });

  afterAll(async () => {
    await database.query(
      'DELETE FROM support.approval_requests WHERE reference_id IN (SELECT refund_id FROM support.exceptional_refunds WHERE order_id = $1)',
      [orderId],
    );
    await database.query('DELETE FROM support.exceptional_refunds WHERE order_id = $1', [orderId]);
    await database.onModuleDestroy();
  });

  it('stores a request, pays it once after approval and links its approval to the order', async () => {
    const created = await service.request(orderId, 100_000, 'Late delivery', 'cskh');
    await approvals.decideApproval(created.approvalId, 'lead', 'SUPPORT_LEAD', 'APPROVE');

    const paid = await service.pay(created.refundId, 'finance');

    expect(paid).toMatchObject({ status: 'PAID', paidBy: 'finance', approvalStatus: 'EXECUTED' });
    expect(paid.paidAt).toBeDefined();
    await expect(service.pay(created.refundId, 'finance')).rejects.toThrow('already been paid');
    expect(await service.list(orderId)).toEqual([paid]);
    const linked = await service.withOrderIds(await approvals.listApprovals({ requestType: 'EXCEPTION_REFUND' }));
    expect(linked.find((item) => item.approvalId === created.approvalId)?.orderId).toBe(orderId);
  });
});
