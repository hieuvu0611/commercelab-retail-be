-- +goose Up
ALTER TABLE fulfillment.shipments ADD COLUMN due_at TIMESTAMPTZ;
UPDATE fulfillment.shipments SET due_at = created_at + INTERVAL '3 days';
ALTER TABLE fulfillment.shipments ALTER COLUMN due_at SET NOT NULL;

-- +goose Down
ALTER TABLE fulfillment.shipments DROP COLUMN due_at;
