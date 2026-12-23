-- +goose Up
CREATE TABLE IF NOT EXISTS notifications.refund_watch (
    order_id   VARCHAR(64) PRIMARY KEY,
    due_at     TIMESTAMPTZ,
    settled_at TIMESTAMPTZ
);

-- +goose Down
DROP TABLE IF EXISTS notifications.refund_watch;
