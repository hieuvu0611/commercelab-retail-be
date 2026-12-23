-- +goose Up
ALTER TABLE support.order_line_return_ceilings ADD COLUMN warehouse_id VARCHAR(64) NOT NULL DEFAULT 'WH-HCM-01';
ALTER TABLE support.order_line_return_ceilings DROP CONSTRAINT order_line_return_ceilings_pkey;
ALTER TABLE support.order_line_return_ceilings ADD PRIMARY KEY (order_id, sku_id, warehouse_id);
-- +goose Down
DELETE FROM support.order_line_return_ceilings;
ALTER TABLE support.order_line_return_ceilings DROP CONSTRAINT order_line_return_ceilings_pkey;
ALTER TABLE support.order_line_return_ceilings DROP COLUMN warehouse_id;
ALTER TABLE support.order_line_return_ceilings ADD PRIMARY KEY (order_id, sku_id);
