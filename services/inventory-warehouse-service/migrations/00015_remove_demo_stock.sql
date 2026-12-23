-- +goose Up
CREATE TEMPORARY TABLE removable_demo_stock ON COMMIT DROP AS
    SELECT s.sku_id, s.warehouse_id FROM inventory.stock_items s
    WHERE s.sku_id IN ('SKU-BALO-BLACK-20L', 'SKU-BOTTLE-BLUE-500ML')
      AND s.warehouse_id IN ('WH-HCM-01', 'WH-HN-01')
      AND s.reserved = 0 AND s.committed = 0 AND s.in_transit = 0
      AND NOT EXISTS (SELECT 1 FROM inventory.stock_movements m
                      WHERE m.sku_id = s.sku_id AND m.warehouse_id = s.warehouse_id
                        AND (m.type <> 'OPENING' OR m.actor_id <> 'system:migration'));
DELETE FROM inventory.stock_movements WHERE (sku_id, warehouse_id) IN (SELECT sku_id, warehouse_id FROM removable_demo_stock);
DELETE FROM inventory.stock_items WHERE (sku_id, warehouse_id) IN (SELECT sku_id, warehouse_id FROM removable_demo_stock);

-- +goose Down
SELECT 1;
