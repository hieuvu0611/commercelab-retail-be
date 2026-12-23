import { ConflictException } from '@nestjs/common';
import { PoolClient } from 'pg';

export interface CeilingLine {
  orderId: string;
  skuId: string;
  warehouseId: string;
  quantity: number;
  deliveredQty: number;
  unitPaidVnd: number;
}

export async function lockOrder(client: PoolClient, orderId: string): Promise<void> {
  await client.query('SELECT pg_advisory_xact_lock(hashtextextended($1, 0))', [orderId]);
}

export async function reserveCeiling(client: PoolClient, line: CeilingLine): Promise<void> {
  const held = await client.query(
    `SELECT COALESCE(SUM(CASE WHEN r.status = 'REFUNDED' THEN i.accepted_qty ELSE i.quantity END), 0) AS held
     FROM support.rma_items i JOIN support.rma_requests r USING (rma_id)
     WHERE r.order_id = $1 AND i.sku_id = $2 AND r.warehouse_id = $3
       AND r.status <> 'REJECTED' AND r.reason <> 'UNDELIVERED'`,
    [line.orderId, line.skuId, line.warehouseId],
  );
  if (Number(held.rows[0]?.held ?? 0) + line.quantity > line.deliveredQty) {
    throw new ConflictException('Return quantities exceed eligible delivery at a single warehouse (I07)');
  }
  await client.query(
    `INSERT INTO support.order_line_return_ceilings (order_id, sku_id, warehouse_id, delivered_qty, unit_paid_vnd)
     VALUES ($1, $2, $3, $4, $5)
     ON CONFLICT (order_id, sku_id, warehouse_id) DO UPDATE SET delivered_qty = EXCLUDED.delivered_qty`,
    [line.orderId, line.skuId, line.warehouseId, line.deliveredQty, line.unitPaidVnd],
  );
}

export async function refreshCeilings(client: PoolClient, orderId: string): Promise<void> {
  await client.query(
    `UPDATE support.order_line_return_ceilings c SET
       returned_accepted_qty = (
         SELECT COALESCE(SUM(i.accepted_qty), 0)
         FROM support.rma_items i JOIN support.rma_requests r USING (rma_id)
         WHERE r.order_id = c.order_id AND i.sku_id = c.sku_id AND r.warehouse_id = c.warehouse_id
           AND r.status = 'REFUNDED' AND r.reason <> 'UNDELIVERED'
       ),
       return_open_qty = (
         SELECT COALESCE(SUM(i.quantity), 0)
         FROM support.rma_items i JOIN support.rma_requests r USING (rma_id)
         WHERE r.order_id = c.order_id AND i.sku_id = c.sku_id AND r.warehouse_id = c.warehouse_id
           AND r.status NOT IN ('REFUNDED', 'REJECTED') AND r.reason <> 'UNDELIVERED'
       )
     WHERE c.order_id = $1`,
    [orderId],
  );
}
