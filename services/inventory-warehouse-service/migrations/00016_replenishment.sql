-- +goose Up
CREATE TABLE inventory.reorder_levels (
    warehouse_id  VARCHAR(32) NOT NULL,
    sku_id        VARCHAR(64) NOT NULL,
    reorder_level BIGINT NOT NULL,
    updated_by    VARCHAR(64) NOT NULL,
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (warehouse_id, sku_id),
    CONSTRAINT chk_reorder_level_non_negative CHECK (reorder_level >= 0)
);

CREATE TABLE inventory.replenishment_requests (
    request_id    VARCHAR(64) PRIMARY KEY,
    warehouse_id  VARCHAR(32) NOT NULL,
    sku_id        VARCHAR(64) NOT NULL,
    quantity      BIGINT NOT NULL,
    reason        TEXT NOT NULL,
    status        VARCHAR(16) NOT NULL DEFAULT 'PENDING',
    requested_by  VARCHAR(64) NOT NULL,
    decided_by    VARCHAR(64) NOT NULL DEFAULT '',
    decided_at    TIMESTAMPTZ,
    decision_note TEXT NOT NULL DEFAULT '',
    po_id         VARCHAR(64) UNIQUE REFERENCES inventory.purchase_orders(po_id),
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT chk_replenishment_quantity CHECK (quantity > 0),
    CONSTRAINT chk_replenishment_status CHECK (status IN ('PENDING', 'APPROVED', 'REJECTED', 'ORDERED')),
    CONSTRAINT chk_replenishment_maker_checker CHECK (decided_by <> requested_by),
    CONSTRAINT chk_replenishment_order_link CHECK ((status = 'ORDERED') = (po_id IS NOT NULL))
);

CREATE UNIQUE INDEX uq_replenishment_open ON inventory.replenishment_requests(warehouse_id, sku_id)
    WHERE status IN ('PENDING', 'APPROVED');
CREATE INDEX idx_replenishment_warehouse_status ON inventory.replenishment_requests(warehouse_id, status, created_at DESC);

-- +goose Down
DROP TABLE IF EXISTS inventory.replenishment_requests;
DROP TABLE IF EXISTS inventory.reorder_levels;
