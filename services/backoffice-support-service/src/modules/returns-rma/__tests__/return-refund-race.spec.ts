import { ConflictException } from '@nestjs/common';
import { ReturnsRmaService } from '../returns.service';
import { PaymentClient, PaymentSummaryView } from '../payment.client';
import { MakerCheckerPolicyService } from '../../../common/guards/maker-checker.guard';
import { DatabaseService } from '../../../database/database.service';
import { seedSc01Order } from './sc01-order.fixture';

class RepeatSafePayments extends PaymentClient {
  private readonly done = new Set<string>();
  payouts = 0;

  async reserveRefundCeiling(orderId: string, amountVnd: number, referenceId?: string): Promise<PaymentSummaryView> {
    if (this.done.has(`reserve:${referenceId}`)) return this.getSummary(orderId)!;
    const view = await super.reserveRefundCeiling(orderId, amountVnd, referenceId);
    this.done.add(`reserve:${referenceId}`);
    return view;
  }

  async executeRefundPayout(orderId: string, amountVnd: number, referenceId?: string): Promise<PaymentSummaryView> {
    if (this.done.has(`payout:${referenceId}`)) return this.getSummary(orderId)!;
    const view = await super.executeRefundPayout(orderId, amountVnd, referenceId);
    this.done.add(`payout:${referenceId}`);
    this.payouts += 1;
    return view;
  }
}

const onPostgres = process.env.DATABASE_URL_SUPPORT ? describe : describe.skip;

onPostgres('refund against a second copy of the service', () => {
  const skuId = 'SKU-BALO-BLACK-20L';
  let payments: RepeatSafePayments;
  let databases: DatabaseService[];
  let first: ReturnsRmaService;
  let second: ReturnsRmaService;
  const created: string[] = [];

  beforeEach(() => {
    payments = new RepeatSafePayments();
    databases = [new DatabaseService(), new DatabaseService()];
    [first, second] = databases.map((database) => {
      database.onModuleInit();
      const service = new ReturnsRmaService(database, payments, new MakerCheckerPolicyService(database));
      seedSc01Order(service, payments);
      return service;
    });
  });

  afterEach(async () => {
    for (const table of ['rma_timeline', 'rma_items', 'rma_requests']) {
      await databases[0].query(`DELETE FROM support.${table} WHERE rma_id = ANY($1)`, [created]);
    }
    await Promise.all(databases.map((database) => database.onModuleDestroy()));
  });

  async function inspectedReturn(name: string): Promise<string> {
    const rmaId = `RMA-RACE-${name}-${Date.now()}`;
    created.push(rmaId);
    await first.openRmaRequest({ rmaId, orderId: 'O-001', reason: 'CHANGED_MIND', lines: [{ skuId, quantity: 1 }] });
    await first.receiveRma(rmaId, 'warehouse');
    await first.submitQcResult(rmaId, [{ skuId, passedQuantity: 1, failedQuantity: 0 }], 'quality');
    await first.decideRefund(rmaId, { lines: [{ skuId, acceptedQuantity: 1 }], sellerFault: false }, 'support');
    await second.ensureHydrated();
    return rmaId;
  }

  async function storedStatus(rmaId: string): Promise<string> {
    const result = await databases[0].query('SELECT status FROM support.rma_requests WHERE rma_id = $1', [rmaId]);
    return result.rows[0].status;
  }

  function holdPayout() {
    let release!: () => void;
    let arrived!: () => void;
    const gate = new Promise<void>((resolve) => (release = resolve));
    const reached = new Promise<void>((resolve) => (arrived = resolve));
    const payout = payments.executeRefundPayout.bind(payments);
    jest.spyOn(payments, 'executeRefundPayout').mockImplementationOnce(async (orderId, amountVnd, referenceId) => {
      arrived();
      await gate;
      return payout(orderId, amountVnd, referenceId);
    });
    return { reached, release };
  }

  it('refuses a rejection from another copy while the money is being paid', async () => {
    const rmaId = await inspectedReturn('reject');
    const payout = holdPayout();
    const refund = first.disburseRefund(rmaId, 'finance');
    await payout.reached;
    await expect(Promise.resolve().then(() => second.rejectReturn(rmaId, 'no', 'support'))).rejects.toThrow(ConflictException);
    payout.release();
    await refund;
    expect(await storedStatus(rmaId)).toBe('REFUNDED');
  });

  it('completes a half-paid refund once when it is asked again on another copy', async () => {
    const rmaId = await inspectedReturn('retry');
    jest.spyOn(payments, 'executeRefundPayout').mockRejectedValueOnce(new Error('payout down'));
    await expect(first.disburseRefund(rmaId, 'finance')).rejects.toThrow('payout down');
    expect(await storedStatus(rmaId)).toBe('REFUND_PENDING');
    await second.disburseRefund(rmaId, 'finance');
    expect(await storedStatus(rmaId)).toBe('REFUNDED');
    expect(payments.getSummary('O-001')).toMatchObject({ refundPending: 0, refundedAmount: 270_000 });
    expect(payments.payouts).toBe(1);
  });

  it('refuses a rejection on the same copy during the payout and still saves the refund', async () => {
    const rmaId = await inspectedReturn('same');
    const payout = holdPayout();
    const refund = first.disburseRefund(rmaId, 'finance');
    await payout.reached;
    await expect(Promise.resolve().then(() => first.rejectReturn(rmaId, 'no', 'support'))).rejects.toThrow(ConflictException);
    payout.release();
    await refund;
    expect(await storedStatus(rmaId)).toBe('REFUNDED');
  });
});
