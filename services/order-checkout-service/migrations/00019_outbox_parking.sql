-- +goose Up
ALTER TABLE orders.outbox_events ADD COLUMN IF NOT EXISTS last_error TEXT;
ALTER TABLE orders.outbox_events DROP CONSTRAINT IF EXISTS outbox_events_status_check;
ALTER TABLE orders.outbox_events ADD CONSTRAINT outbox_events_status_check CHECK (status IN ('PENDING', 'PUBLISHED', 'PARKED'));
CREATE INDEX IF NOT EXISTS idx_orders_outbox_parked ON orders.outbox_events (aggregate_type, aggregate_id) WHERE status = 'PARKED';

-- +goose Down
DROP INDEX IF EXISTS orders.idx_orders_outbox_parked;
UPDATE orders.outbox_events SET status = 'PENDING' WHERE status = 'PARKED';
ALTER TABLE orders.outbox_events DROP CONSTRAINT IF EXISTS outbox_events_status_check;
ALTER TABLE orders.outbox_events ADD CONSTRAINT outbox_events_status_check CHECK (status IN ('PENDING', 'PUBLISHED'));
ALTER TABLE orders.outbox_events DROP COLUMN IF EXISTS last_error;
