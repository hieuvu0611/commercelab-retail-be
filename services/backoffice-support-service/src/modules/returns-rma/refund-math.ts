import type { ReturnCaseRecord } from './returns.service';

export function refundForUnits(lineNetVnd: number, lineQuantity: number, alreadyAccepted: number, units: number): number {
  const upTo = (count: number) => Math.floor((lineNetVnd * count) / lineQuantity);
  return upTo(alreadyAccepted + units) - upTo(alreadyAccepted);
}

export function priceDecision(
  record: ReturnCaseRecord,
  otherReturns: ReturnCaseRecord[],
  accepted: ReadonlyMap<string, number>,
  sellerFault: boolean,
): { goodsVnd: number; shippingVnd: number; units: number } {
  const counted = otherReturns.filter(
    (other) => other.returnId !== record.returnId && other.status !== 'REJECTED' && !other.linkedOrderId,
  );
  let goodsVnd = 0;
  let units = 0;
  for (const item of record.items) {
    const acceptedUnits = accepted.get(item.skuId) ?? 0;
    const alreadyAccepted = counted
      .flatMap((other) => other.items)
      .filter((other) => other.skuId === item.skuId)
      .reduce((total, other) => total + other.acceptedQuantity, 0);
    const lineQuantity = item.lineQuantity || item.quantity;
    const lineNetVnd = item.lineQuantity ? item.lineNetVnd : item.allocatedUnitPaidVnd * item.quantity;
    goodsVnd += refundForUnits(lineNetVnd, lineQuantity, alreadyAccepted, acceptedUnits);
    units += acceptedUnits;
  }
  return { goodsVnd, units, shippingVnd: sellerFault ? shippingDue(record, counted, units) : 0 };
}

function shippingDue(record: ReturnCaseRecord, counted: ReturnCaseRecord[], units: number): number {
  if (record.orderUnits === 0) {
    const everyUnit = units === record.items.reduce((total, item) => total + item.quantity, 0);
    return everyUnit ? record.shippingRefundVnd : 0;
  }
  const faultUnits = counted
    .filter((other) => other.sellerFault)
    .flatMap((other) => other.items)
    .reduce((total, item) => total + item.acceptedQuantity, units);
  const alreadyRefunded = counted.some((other) => other.decidedAt && other.shippingRefundVnd > 0);
  return faultUnits === record.orderUnits && !alreadyRefunded ? record.orderShippingFeeVnd : 0;
}
