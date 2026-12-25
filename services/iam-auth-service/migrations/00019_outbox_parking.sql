-- +goose Up
ALTER TABLE iam.outbox_events ADD COLUMN IF NOT EXISTS last_error TEXT;
ALTER TABLE iam.outbox_events DROP CONSTRAINT IF EXISTS outbox_events_status_check;
ALTER TABLE iam.outbox_events ADD CONSTRAINT outbox_events_status_check CHECK (status IN ('PENDING', 'PUBLISHED', 'PARKED'));
CREATE INDEX IF NOT EXISTS idx_iam_outbox_parked ON iam.outbox_events (aggregate_type, aggregate_id) WHERE status = 'PARKED';

-- +goose Down
DROP INDEX IF EXISTS iam.idx_iam_outbox_parked;
UPDATE iam.outbox_events SET status = 'PENDING' WHERE status = 'PARKED';
ALTER TABLE iam.outbox_events DROP CONSTRAINT IF EXISTS outbox_events_status_check;
ALTER TABLE iam.outbox_events ADD CONSTRAINT outbox_events_status_check CHECK (status IN ('PENDING', 'PUBLISHED'));
ALTER TABLE iam.outbox_events DROP COLUMN IF EXISTS last_error;
