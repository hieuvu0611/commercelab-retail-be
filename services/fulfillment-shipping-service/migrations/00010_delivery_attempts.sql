-- +goose Up
ALTER TABLE fulfillment.shipments ADD COLUMN delivery_attempts INT NOT NULL DEFAULT 1;
-- +goose Down
ALTER TABLE fulfillment.shipments DROP COLUMN delivery_attempts;
