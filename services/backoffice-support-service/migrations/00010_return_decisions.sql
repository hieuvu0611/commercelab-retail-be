-- +goose Up
ALTER TABLE support.rma_items
    ADD COLUMN accepted_qty BIGINT NOT NULL DEFAULT 0,
    ADD COLUMN line_quantity BIGINT NOT NULL DEFAULT 0,
    ADD COLUMN line_net_vnd BIGINT NOT NULL DEFAULT 0;
ALTER TABLE support.rma_requests
    ADD COLUMN seller_fault BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN decided_by VARCHAR(64),
    ADD COLUMN decided_at TIMESTAMPTZ,
    ADD COLUMN order_units BIGINT NOT NULL DEFAULT 0,
    ADD COLUMN order_shipping_fee_vnd BIGINT NOT NULL DEFAULT 0;
UPDATE support.rma_requests SET status = 'REJECTED', notes = 'All units failed inspection' WHERE status = 'QC_FAILED';
UPDATE support.rma_items i SET accepted_qty = i.qc_passed_qty
FROM support.rma_requests r WHERE r.rma_id = i.rma_id AND r.status IN ('REFUND_PENDING', 'REFUNDED');
UPDATE support.rma_requests SET decided_by = 'migration', decided_at = updated_at
WHERE status IN ('REFUND_PENDING', 'REFUNDED');
-- +goose Down
ALTER TABLE support.rma_items DROP COLUMN accepted_qty, DROP COLUMN line_quantity, DROP COLUMN line_net_vnd;
ALTER TABLE support.rma_requests DROP COLUMN seller_fault, DROP COLUMN decided_by, DROP COLUMN decided_at,
    DROP COLUMN order_units, DROP COLUMN order_shipping_fee_vnd;
