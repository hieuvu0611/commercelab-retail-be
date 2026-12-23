import { ConflictException } from '@nestjs/common';
import { ReturnsRmaService } from '../returns.service';
import { OrderClient, OrderDetail, ParcelDetail } from '../order.client';
import { PaymentClient } from '../payment.client';
import { MakerCheckerPolicyService } from '../../../common/guards/maker-checker.guard';
import { DatabaseService } from '../../../database/database.service';

const order: OrderDetail = {
  orderId: 'O-SPLIT',
  customerId: 'user-lan',
  status: 'IN_FULFILLMENT',
  paymentMethod: 'PREPAID',
  shippingFeeVnd: 30_000,
  items: [{ skuId: 'SKU-A', skuName: 'Backpack', quantity: 2, unitPriceVnd: 101, lineDiscountVnd: 1 }],
};

function parcel(index: number, status: string, delivered = 0): ParcelDetail {
  return {
    shipmentId: `SHP-O-SPLIT-${index}`,
    warehouseId: index === 1 ? 'WH-HCM-01' : 'WH-HN-01',
    status,
    items: [{ skuId: 'SKU-A', quantity: 1, pickedQuantity: status === 'STOPPED_FOR_CANCEL' ? 0 : 1, deliveredQuantity: delivered }],
  };
}

describe('refund of undelivered units', () => {
  let orders: OrderClient;
  let service: ReturnsRmaService;

  const serve = (detail: OrderDetail, parcels: ParcelDetail[]) => {
    jest.spyOn(orders, 'getOrder').mockResolvedValue(detail);
    jest.spyOn(orders, 'listParcels').mockResolvedValue(parcels);
  };
  const open = (sellerFault = false) => service.openUndeliveredRefund('O-SPLIT', 'SHP-O-SPLIT-2', sellerFault, 'support');

  beforeEach(() => {
    orders = new OrderClient();
    service = new ReturnsRmaService(new DatabaseService(), new PaymentClient(), new MakerCheckerPolicyService(), orders);
  });

  it('creates one decided case with the exact line amount', async () => {
    serve(order, [parcel(1, 'DELIVERED', 1), parcel(2, 'RETURNED_TO_WAREHOUSE')]);
    const created = await open();
    expect(created).toMatchObject({
      returnId: 'RET-UND-SHP-O-SPLIT-2',
      status: 'QC_PASSED',
      reason: 'UNDELIVERED',
      warehouseId: 'WH-HN-01',
      refundableAmountVnd: 100,
      shippingRefundVnd: 0,
      items: [{ quantity: 1, receivedQuantity: 1, acceptedQuantity: 1 }],
    });
    expect(created.decidedAt).toBeDefined();
    await expect(open()).resolves.toMatchObject({ returnId: created.returnId });
    expect(service.listReturns({ orderId: 'O-SPLIT' })).toHaveLength(1);
  });

  it('refunds the ordered units of a stopped blocked parcel', async () => {
    serve(order, [parcel(1, 'IN_TRANSIT'), parcel(2, 'STOPPED_FOR_CANCEL')]);
    await expect(open()).resolves.toMatchObject({ refundableAmountVnd: 100, items: [{ quantity: 1 }] });
  });

  it.each([
    ['cash on delivery', { ...order, paymentMethod: 'COD' }, [parcel(1, 'DELIVERED', 1), parcel(2, 'RETURNED_TO_WAREHOUSE')], /Cash on delivery/],
    ['a cancelled order', { ...order, status: 'CANCELLED' }, [parcel(1, 'DELIVERED', 1), parcel(2, 'RETURNED_TO_WAREHOUSE')], /cancelled/],
    ['nothing delivered', order, [parcel(1, 'STOPPED_FOR_CANCEL'), parcel(2, 'RETURNED_TO_WAREHOUSE')], /Cancel the order instead/],
    ['a parcel still out', order, [parcel(1, 'DELIVERED', 1), parcel(2, 'IN_TRANSIT')], /returned or stopped/],
  ])('refuses %s', async (_name, detail, parcels, message) => {
    serve(detail, parcels);
    await expect(open()).rejects.toThrow(ConflictException);
    await expect(open()).rejects.toThrow(message);
    expect(service.listReturns({ orderId: 'O-SPLIT' })).toEqual([]);
  });
});
