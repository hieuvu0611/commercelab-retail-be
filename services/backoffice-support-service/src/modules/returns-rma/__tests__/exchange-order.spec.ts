import { ConflictException, ServiceUnavailableException } from '@nestjs/common';
import { ReturnsRmaService } from '../returns.service';
import { ExchangeRefused, OrderClient, OrderDetail } from '../order.client';
import { PaymentClient } from '../payment.client';
import { MakerCheckerPolicyService } from '../../../common/guards/maker-checker.guard';
import { DatabaseService } from '../../../database/database.service';
import { seedSc01Order } from './sc01-order.fixture';

const skuId = 'SKU-BALO-BLACK-20L';
const request = { lines: [{ skuId, replacementSkuId: 'SKU-BALO-RED-20L' }], sellerFault: false };

const replacement = (status: string): OrderDetail => ({
  orderId: 'O-NEW',
  customerId: 'cust-default',
  status,
  paymentMethod: 'EXCHANGE',
  shippingFeeVnd: 0,
  items: [],
});

describe('exchange of a return', () => {
  let service: ReturnsRmaService;
  let payments: PaymentClient;
  let orders: OrderClient;
  let create: jest.SpyInstance;
  let returnId: string;

  beforeEach(async () => {
    payments = new PaymentClient();
    orders = new OrderClient();
    create = jest.spyOn(orders, 'createExchange').mockResolvedValue({ orderId: 'O-NEW' });
    jest.spyOn(orders, 'getOrder').mockResolvedValue(replacement('CONFIRMED'));
    service = new ReturnsRmaService(new DatabaseService(), payments, new MakerCheckerPolicyService(), orders);
    seedSc01Order(service, payments);
    ({ returnId } = await service.openRmaRequest({ orderId: 'O-001', reason: 'DEFECTIVE', lines: [{ skuId, quantity: 1 }] }));
    await service.receiveRma(returnId, 'warehouse');
    await service.submitQcResult(returnId, [{ skuId, passedQuantity: 1, failedQuantity: 0 }], 'quality');
  });

  it('stores the replacement order and pays nothing', async () => {
    await expect(service.exchangeReturn(returnId, request, 'support')).resolves.toMatchObject({
      linkedOrderId: 'O-NEW',
      isExchange: true,
      refundableAmountVnd: 0,
      items: [{ skuId, acceptedQuantity: 1 }],
    });
    expect(create).toHaveBeenCalledWith({
      returnId,
      originalOrderId: 'O-001',
      warehouseId: 'WH-HCM-01',
      attempt: 1,
      items: [{ skuId: 'SKU-BALO-RED-20L', replacesSkuId: skuId, quantity: 1 }],
    });
    await expect(service.disburseRefund(returnId, 'finance')).rejects.toThrow(/linked to exchange order/);
    await expect(service.rejectReturn(returnId, 'no', 'support')).rejects.toThrow(/linked to exchange order/);
    await expect(service.exchangeReturn(returnId, request, 'support')).rejects.toThrow(ConflictException);
  });

  it('frees the return when the replacement is refused and counts the next attempt', async () => {
    create.mockRejectedValueOnce(new ExchangeRefused('The replacement is out of stock in this warehouse'));
    await expect(service.exchangeReturn(returnId, request, 'support')).rejects.toThrow('out of stock');
    expect(service.getReturn(returnId)).toMatchObject({ isExchange: false });
    expect(service.getReturn(returnId).linkedOrderId).toBeUndefined();
    await service.exchangeReturn(returnId, request, 'support');
    expect(create).toHaveBeenLastCalledWith(expect.objectContaining({ attempt: 2 }));
  });

  it('keeps the claim while the outcome is unknown so only a retry can continue', async () => {
    create.mockRejectedValueOnce(new ServiceUnavailableException('order service unavailable'));
    await expect(service.exchangeReturn(returnId, request, 'support')).rejects.toThrow(ServiceUnavailableException);
    await expect(service.decideRefund(returnId, { lines: [{ skuId, acceptedQuantity: 1 }], sellerFault: false }, 'support'))
      .rejects.toThrow(ConflictException);
    await expect(service.exchangeReturn(returnId, request, 'support')).resolves.toMatchObject({ linkedOrderId: 'O-NEW' });
    expect(create).toHaveBeenLastCalledWith(expect.objectContaining({ attempt: 1 }));
  });

  it('allows a refund decision once the replacement was cancelled', async () => {
    await service.exchangeReturn(returnId, request, 'support');
    jest.spyOn(orders, 'getOrder').mockResolvedValue(replacement('CANCELLED'));
    await expect(
      service.decideRefund(returnId, { lines: [{ skuId, acceptedQuantity: 1 }], sellerFault: false }, 'support'),
    ).resolves.toMatchObject({ refundableAmountVnd: 270_000 });
    expect(service.getReturn(returnId).linkedOrderId).toBeUndefined();
  });

  it('lists every eligible line before claiming the return', async () => {
    await expect(service.exchangeReturn(returnId, { lines: [], sellerFault: false }, 'support')).rejects.toThrow(/every eligible/);
    expect(create).not.toHaveBeenCalled();
  });

  it('refuses a return of a replacement order', async () => {
    const env = { ...process.env };
    const fetchBefore = global.fetch;
    process.env.ORDER_SERVICE_URL = 'http://orders.test';
    process.env.FULFILLMENT_SERVICE_URL = 'http://fulfillment.test';
    process.env.INTERNAL_SERVICE_TOKEN = 'test-internal-token';
    global.fetch = jest.fn(async (url: string | URL | Request) =>
      String(url).includes('shipments')
        ? Response.json({ data: [] })
        : Response.json({ data: { customerId: 'cust-default', paymentMethod: 'EXCHANGE', items: [] } }),
    );
    try {
      await expect(
        service.openRmaRequest({ orderId: 'O-NEW', reason: 'DEFECTIVE', lines: [{ skuId, quantity: 1 }] }),
      ).rejects.toThrow('A replacement order cannot be returned; contact support');
    } finally {
      global.fetch = fetchBefore;
      process.env = env;
    }
  });
});
