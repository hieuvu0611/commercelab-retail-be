import { Pool } from 'pg';
import { DatabaseService } from '../../../database/database.service';
import { MakerCheckerPolicyService } from '../../../common/guards/maker-checker.guard';
import { PaymentClient } from '../payment.client';
import { ReturnsRmaService } from '../returns.service';
import { seedSc01Order } from './sc01-order.fixture';

describe('refund of a rejected return', () => {
  afterEach(() => {
    delete process.env.DATABASE_URL_SUPPORT;
  });

  it('is null as soon as the return is rejected', async () => {
    const paymentClient = new PaymentClient();
    const service = new ReturnsRmaService(new DatabaseService(), paymentClient, new MakerCheckerPolicyService());
    seedSc01Order(service, paymentClient);
    const opened = await service.openRmaRequest(
      { orderId: 'O-001', reason: 'CHANGED_MIND', lines: [{ skuId: 'SKU-BALO-BLACK-20L', quantity: 1 }] },
      'user-lan',
    );

    const rejected = await service.rejectReturn(opened.returnId, 'worn', 'support-1');

    expect(rejected.refund).toBeNull();
  });

  it('is null for a rejected return loaded from the database', async () => {
    process.env.DATABASE_URL_SUPPORT = 'postgres://fake';
    const row = (rmaId: string, status: string) => ({
      rma_id: rmaId,
      order_id: 'O-001',
      customer_id: 'user-lan',
      status,
      reason: 'CHANGED_MIND',
      refundable_amount_vnd: 270_000,
      shipping_refund_vnd: 0,
      created_at: '2026-12-01T00:00:00Z',
      updated_at: '2026-12-01T00:00:00Z',
    });
    const database = new DatabaseService();
    jest.spyOn(database, 'getPool').mockReturnValue(new Pool());
    jest.spyOn(database, 'query').mockImplementation(async (sql) => {
      const rows = sql.includes('FROM support.rma_requests') ? [row('RET-NO', 'REJECTED'), row('RET-OPEN', 'REQUESTED')] : [];
      return { rows, rowCount: rows.length, command: 'SELECT', oid: 0, fields: [] };
    });
    const service = new ReturnsRmaService(database, new PaymentClient(), new MakerCheckerPolicyService());

    await service.ensureHydrated();

    expect(service.getReturn('RET-NO').refund).toBeNull();
    expect(service.getReturn('RET-OPEN').refund?.amountVnd).toBe(270_000);
  });
});
