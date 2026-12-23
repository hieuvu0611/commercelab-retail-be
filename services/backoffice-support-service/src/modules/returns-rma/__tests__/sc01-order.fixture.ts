import { PaymentClient } from '../payment.client';
import { ReturnsRmaService } from '../returns.service';

export function seedSc01Order(returns: ReturnsRmaService, payments: PaymentClient): void {
  const deliveredAt = new Date().toISOString();
  const lines = [
    { skuId: 'SKU-BALO-BLACK-20L', deliveredQty: 2, allocatedUnitPaidVnd: 270_000 },
    { skuId: 'SKU-BOTTLE-BLUE-500ML', deliveredQty: 1, allocatedUnitPaidVnd: 90_000 },
  ];
  for (const line of lines) {
    returns.seedCeiling({
      ...line,
      orderId: 'O-001',
      returnedAcceptedQty: 0,
      returnOpenQty: 0,
      shippingFeeVnd: 30_000,
      deliveredAt,
    });
  }
  payments.setSummary('O-001', { capturedAmount: 660_000, refundedAmount: 0, refundPending: 0 });
}
