-- +goose Up
ALTER TABLE inventory.stock_adjustments ADD COLUMN quarantined_qty BIGINT NOT NULL DEFAULT 0;
UPDATE inventory.stock_adjustments SET quarantined_qty = -diff_qty WHERE diff_qty < 0 AND status = 'PENDING_APPROVAL';

-- +goose Down
ALTER TABLE inventory.stock_adjustments DROP COLUMN quarantined_qty;
