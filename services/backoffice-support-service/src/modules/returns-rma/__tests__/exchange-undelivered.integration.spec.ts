import { ReturnsRmaService } from '../returns.service';
import { ExchangeRefused, OrderClient, OrderDetail } from '../order.client';
import { PaymentClient } from '../payment.client';
import { MakerCheckerPolicyService } from '../../../common/guards/maker-checker.guard';
import { DatabaseService } from '../../../database/database.service';

const onPostgres = process.env.DATABASE_URL_SUPPORT ? describe : describe.skip;

onPostgres('exchange and undelivered refund stored in Postgres', () => {
  const skuId = 'SKU-BALO-BLACK-20L';
  let databases: DatabaseService[];
  let first: ReturnsRmaService;
  let second: ReturnsRmaService;
  let orders: OrderClient;
  let orderId: string;

  beforeEach(() => {
    orderId = `O-EXCU-${Date.now()}`;
    orders = new OrderClient();
    databases = [new DatabaseService(), new DatabaseService()];
    [first, second] = databases.map((database) => {
      database.onModuleInit();
      const service = new ReturnsRmaService(database, new PaymentClient(), new MakerCheckerPolicyService(database), orders);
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

  const stored = async (rmaId: string) =>
    (
      await databases[0].query(
        `SELECT linked_order_id, is_exchange, decided_at, refundable_amount_vnd, accepted_qty
         FROM support.rma_requests JOIN support.rma_items USING (rma_id) WHERE rma_id = $1`,
        [rmaId],
      )
    ).rows[0];

  it('claims, refuses, completes and releases an exchange across two copies', async () => {
    const rmaId = `${orderId}-R`;
    await first.openRmaRequest({ rmaId, orderId, reason: 'DEFECTIVE', lines: [{ skuId, quantity: 1 }] });
    await first.receiveRma(rmaId, 'warehouse');
    await first.submitQcResult(rmaId, [{ skuId, passedQuantity: 1, failedQuantity: 0 }], 'quality');
    const request = { lines: [{ skuId, replacementSkuId: 'SKU-RED' }], sellerFault: false };
    const create = jest
      .spyOn(orders, 'createExchange')
      .mockRejectedValueOnce(new ExchangeRefused('out of stock'))
      .mockResolvedValue({ orderId: 'O-NEW' });

    await expect(first.exchangeReturn(rmaId, request, 'support')).rejects.toThrow('out of stock');
    expect(await stored(rmaId)).toMatchObject({ linked_order_id: null, is_exchange: false });
    await second.exchangeReturn(rmaId, request, 'support');
    expect(create).toHaveBeenLastCalledWith(expect.objectContaining({ attempt: 2 }));
    expect(await stored(rmaId)).toMatchObject({
      linked_order_id: 'O-NEW',
      refundable_amount_vnd: '0',
      accepted_qty: '1',
    });

    jest.spyOn(orders, 'getOrder').mockResolvedValue({ status: 'CANCELLED' } as OrderDetail);
    await first.releaseCancelledExchange(rmaId);
    expect(await stored(rmaId)).toMatchObject({ linked_order_id: null, decided_at: null, accepted_qty: '0' });
    await expect(
      first.decideRefund(rmaId, { lines: [{ skuId, acceptedQuantity: 1 }], sellerFault: false }, 'support'),
    ).resolves.toMatchObject({ refundableAmountVnd: 270_000 });
  });

  it('refuses a refund decision when another copy claimed the exchange after it was read', async () => {
    const rmaId = `${orderId}-R`;
    await first.openRmaRequest({ rmaId, orderId, reason: 'DEFECTIVE', lines: [{ skuId, quantity: 1 }] });
    await first.receiveRma(rmaId, 'warehouse');
    await first.submitQcResult(rmaId, [{ skuId, passedQuantity: 1, failedQuantity: 0 }], 'quality');
    jest.spyOn(orders, 'createExchange').mockRejectedValue(new Error('outcome unknown'));
    const commit = databases[0].transaction.bind(databases[0]);
    jest.spyOn(databases[0], 'transaction').mockImplementationOnce(async (work) => {
      await expect(
        second.exchangeReturn(rmaId, { lines: [{ skuId, replacementSkuId: 'SKU-RED' }], sellerFault: false }, 'support'),
      ).rejects.toThrow('outcome unknown');
      return commit(work);
    });

    await expect(
      first.decideRefund(rmaId, { lines: [{ skuId, acceptedQuantity: 1 }], sellerFault: false }, 'support'),
    ).rejects.toThrow(/changed/);
    expect(await stored(rmaId)).toMatchObject({ linked_order_id: `CLAIM-${rmaId}`, is_exchange: true, decided_at: null });
  });

  it('opens one undelivered case when two copies ask together', async () => {
    jest.spyOn(orders, 'getOrder').mockResolvedValue({
      orderId,
      customerId: 'user-lan',
      status: 'IN_FULFILLMENT',
      paymentMethod: 'PREPAID',
      shippingFeeVnd: 30_000,
      items: [{ skuId, quantity: 2, unitPriceVnd: 101, lineDiscountVnd: 1 }],
    });
    jest.spyOn(orders, 'listParcels').mockResolvedValue(
      [1, 2].map((index) => ({
        shipmentId: `SHP-${orderId}-${index}`,
        warehouseId: 'WH-HCM-01',
        status: index === 1 ? 'DELIVERED' : 'RETURNED_TO_WAREHOUSE',
        items: [{ skuId, quantity: 1, pickedQuantity: 1, deliveredQuantity: index === 1 ? 1 : 0 }],
      })),
    );

    const [one, two] = await Promise.all(
      [first, second].map((service) => service.openUndeliveredRefund(orderId, `SHP-${orderId}-2`, false, 'support')),
    );

    expect(two.returnId).toBe(one.returnId);
    const rows = await databases[0].query('SELECT refundable_amount_vnd FROM support.rma_requests WHERE order_id = $1', [orderId]);
    expect(rows.rows).toEqual([{ refundable_amount_vnd: '100' }]);
  });
});
