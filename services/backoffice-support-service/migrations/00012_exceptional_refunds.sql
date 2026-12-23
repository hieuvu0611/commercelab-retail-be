-- +goose Up
CREATE TABLE support.exceptional_refunds (
    refund_id    VARCHAR(64) PRIMARY KEY,
    order_id     VARCHAR(64) NOT NULL,
    amount_vnd   BIGINT NOT NULL CHECK (amount_vnd > 0),
    reason       TEXT NOT NULL,
    requested_by VARCHAR(64) NOT NULL,
    status       VARCHAR(16) NOT NULL DEFAULT 'REQUESTED' CHECK (status IN ('REQUESTED', 'PAYING', 'PAID')),
    paid_by      VARCHAR(64),
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    paid_at      TIMESTAMPTZ
);
CREATE INDEX idx_exceptional_refunds_order ON support.exceptional_refunds (order_id);
-- +goose Down
DROP TABLE support.exceptional_refunds;
