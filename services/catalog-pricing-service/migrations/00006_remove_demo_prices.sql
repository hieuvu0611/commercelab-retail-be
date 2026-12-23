-- +goose Up
CREATE TEMPORARY TABLE removable_demo_prices ON COMMIT DROP AS
    SELECT p.sku_id FROM pricing.sku_prices p
    WHERE p.sku_id IN ('SKU-BALO-BLACK-20L', 'SKU-BOTTLE-BLUE-500ML')
      AND NOT EXISTS (SELECT 1 FROM pricing.sku_prices o
                      WHERE o.sku_id NOT IN ('SKU-BALO-BLACK-20L', 'SKU-BOTTLE-BLUE-500ML'))
      AND NOT EXISTS (SELECT 1 FROM pricing.sku_price_history h
                      WHERE h.sku_id IN ('SKU-BALO-BLACK-20L', 'SKU-BOTTLE-BLUE-500ML') AND h.changed_by <> 'migration');
DELETE FROM pricing.sku_price_history WHERE sku_id IN (SELECT sku_id FROM removable_demo_prices);
DELETE FROM pricing.sku_prices WHERE sku_id IN (SELECT sku_id FROM removable_demo_prices);

-- +goose Down
SELECT 1;
