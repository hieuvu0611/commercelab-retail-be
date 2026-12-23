import { ConflictException } from '@nestjs/common';
import { ReturnsRmaService } from '../returns.service';
import { PaymentClient } from '../payment.client';
import { MakerCheckerPolicyService } from '../../../common/guards/maker-checker.guard';
import { DatabaseService } from '../../../database/database.service';

const onPostgres = process.env.DATABASE_URL_SUPPORT ? describe : describe.skip;

onPostgres('return ceiling across two copies of the service', () => {
  const skuId = 'SKU-BALO-BLACK-20L';
  let databases: DatabaseService[];
  let first: ReturnsRmaService;
  let second: ReturnsRmaService;
  let orderId: string;

  beforeEach(() => {
    orderId = `O-CEIL-${Date.now()}`;
    databases = [new DatabaseService(), new DatabaseService()];
    [first, second] = databases.map((database) => {
      database.onModuleInit();
      const service = new ReturnsRmaService(database, new PaymentClient(), new MakerCheckerPolicyService(database));
      service.seedCeiling({
        orderId,
        skuId,
        deliveredQty: 1,
        allocatedUnitPaidVnd: 270_000,
        shippingFeeVnd: 30_000,
        deliveredAt: new Date().toISOString(),
      });
      return service;
    });
  });

  afterEach(async () => {
    await databases[0].query('DELETE FROM support.rma_requests WHERE order_id = $1', [orderId]);
    await databases[0].query('DELETE FROM support.order_line_return_ceilings WHERE order_id = $1', [orderId]);
    await Promise.all(databases.map((database) => database.onModuleDestroy()));
  });

  const request = (service: ReturnsRmaService, rmaId: string) =>
    service.openRmaRequest({ rmaId, orderId, reason: 'CHANGED_MIND', lines: [{ skuId, quantity: 1 }] });

  async function storedCeiling(): Promise<{ returned: number; open: number }> {
    const result = await databases[0].query(
      'SELECT returned_accepted_qty, return_open_qty FROM support.order_line_return_ceilings WHERE order_id = $1',
      [orderId],
    );
    return { returned: Number(result.rows[0].returned_accepted_qty), open: Number(result.rows[0].return_open_qty) };
  }

  it('accepts one of two simultaneous requests for the only delivered unit', async () => {
    const outcomes = await Promise.allSettled([
      request(first, `${orderId}-A`),
      request(second, `${orderId}-B`),
    ]);

    expect(outcomes.filter((outcome) => outcome.status === 'fulfilled')).toHaveLength(1);
    const refused = outcomes.find((outcome) => outcome.status === 'rejected') as PromiseRejectedResult;
    expect(refused.reason).toBeInstanceOf(ConflictException);
    expect(refused.reason.message).toContain('I07');
    expect(await storedCeiling()).toEqual({ returned: 0, open: 1 });
  });

  it('shows a return on the other copy and accepts the unit again after a rejection', async () => {
    await second.ensureHydrated();
    await request(first, `${orderId}-A`);
    await second.ensureHydrated();
    expect(second.listReturns({ orderId })).toMatchObject([{ returnId: `${orderId}-A`, status: 'REQUESTED' }]);

    await second.rejectReturn(`${orderId}-A`, 'not eligible', 'support');
    expect(await storedCeiling()).toEqual({ returned: 0, open: 0 });
    await expect(request(first, `${orderId}-B`)).resolves.toMatchObject({ status: 'REQUESTED' });
    expect(await storedCeiling()).toEqual({ returned: 0, open: 1 });
  });
});
