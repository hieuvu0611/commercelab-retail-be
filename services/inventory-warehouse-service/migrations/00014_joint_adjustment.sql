-- +goose Up
ALTER TABLE inventory.stock_adjustments
    ADD COLUMN first_checker_id VARCHAR(64) NOT NULL DEFAULT '',
    ADD COLUMN first_checker_role VARCHAR(32) NOT NULL DEFAULT '';
-- +goose Down
ALTER TABLE inventory.stock_adjustments DROP COLUMN first_checker_id, DROP COLUMN first_checker_role;
