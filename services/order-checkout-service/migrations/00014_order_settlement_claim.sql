-- +goose Up
ALTER TABLE orders.orders ADD COLUMN IF NOT EXISTS settling_to VARCHAR(32) NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE orders.orders DROP COLUMN IF EXISTS settling_to;
