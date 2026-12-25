-- +goose Up
ALTER TABLE inventory.replenishment_requests
    ADD COLUMN cancelled_by        VARCHAR(64) NOT NULL DEFAULT '',
    ADD COLUMN cancelled_at        TIMESTAMPTZ,
    ADD COLUMN cancellation_reason TEXT NOT NULL DEFAULT '',
    ADD COLUMN cancellation_code   VARCHAR(64) NOT NULL DEFAULT '',
    DROP CONSTRAINT chk_replenishment_status,
    ADD CONSTRAINT chk_replenishment_status CHECK (status IN ('PENDING', 'APPROVED', 'REJECTED', 'ORDERED', 'CANCELLED'));

ALTER TABLE inventory.purchase_orders
    ADD COLUMN replenishment_request_id VARCHAR(64) REFERENCES inventory.replenishment_requests (request_id);

UPDATE inventory.purchase_orders p
SET replenishment_request_id = r.request_id
FROM inventory.replenishment_requests r
WHERE r.po_id = p.po_id;

WITH stranded AS (
    SELECT r.request_id,
           row_number() OVER (PARTITION BY r.warehouse_id, r.sku_id ORDER BY r.created_at DESC, r.request_id) = 1
           AND NOT EXISTS (
               SELECT 1 FROM inventory.replenishment_requests o
               WHERE o.warehouse_id = r.warehouse_id AND o.sku_id = r.sku_id AND o.status IN ('PENDING', 'APPROVED')
           ) AS can_reopen
    FROM inventory.replenishment_requests r
    JOIN inventory.purchase_orders p ON p.po_id = r.po_id
    WHERE p.status = 'REJECTED'
)
UPDATE inventory.replenishment_requests r
SET status            = CASE WHEN s.can_reopen THEN 'APPROVED' ELSE 'CANCELLED' END,
    cancelled_at      = CASE WHEN s.can_reopen THEN NULL ELSE NOW() END,
    cancellation_code = CASE WHEN s.can_reopen THEN '' ELSE 'SUPERSEDED_AFTER_PO_REJECTION' END,
    po_id             = NULL,
    updated_at        = NOW()
FROM stranded s
WHERE r.request_id = s.request_id;

-- +goose Down
UPDATE inventory.replenishment_requests SET status = 'REJECTED' WHERE status = 'CANCELLED';
ALTER TABLE inventory.purchase_orders DROP COLUMN replenishment_request_id;
ALTER TABLE inventory.replenishment_requests
    DROP CONSTRAINT chk_replenishment_status,
    ADD CONSTRAINT chk_replenishment_status CHECK (status IN ('PENDING', 'APPROVED', 'REJECTED', 'ORDERED')),
    DROP COLUMN cancellation_code,
    DROP COLUMN cancellation_reason,
    DROP COLUMN cancelled_at,
    DROP COLUMN cancelled_by;
