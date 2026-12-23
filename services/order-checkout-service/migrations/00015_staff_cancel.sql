-- +goose Up
ALTER TABLE orders.orders
    ADD COLUMN cancelled_by VARCHAR(64) NOT NULL DEFAULT '',
    ADD COLUMN cancel_reason VARCHAR(255) NOT NULL DEFAULT '';
-- +goose Down
ALTER TABLE orders.orders DROP COLUMN cancelled_by, DROP COLUMN cancel_reason;
