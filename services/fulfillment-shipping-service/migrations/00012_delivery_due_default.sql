-- +goose Up
ALTER TABLE fulfillment.shipments ALTER COLUMN due_at SET DEFAULT NOW() + INTERVAL '3 days';

-- +goose Down
ALTER TABLE fulfillment.shipments ALTER COLUMN due_at DROP DEFAULT;
