-- +goose Up
ALTER TABLE payments.outbox_events ADD COLUMN IF NOT EXISTS last_error TEXT;
ALTER TABLE payments.outbox_events DROP CONSTRAINT IF EXISTS outbox_events_status_check;
ALTER TABLE payments.outbox_events ADD CONSTRAINT outbox_events_status_check CHECK (status IN ('PENDING', 'PUBLISHED', 'PARKED'));
CREATE INDEX IF NOT EXISTS idx_payments_outbox_parked ON payments.outbox_events (aggregate_type, aggregate_id) WHERE status = 'PARKED';

-- +goose Down
DROP INDEX IF EXISTS payments.idx_payments_outbox_parked;
UPDATE payments.outbox_events SET status = 'PENDING' WHERE status = 'PARKED';
ALTER TABLE payments.outbox_events DROP CONSTRAINT IF EXISTS outbox_events_status_check;
ALTER TABLE payments.outbox_events ADD CONSTRAINT outbox_events_status_check CHECK (status IN ('PENDING', 'PUBLISHED'));
ALTER TABLE payments.outbox_events DROP COLUMN IF EXISTS last_error;
