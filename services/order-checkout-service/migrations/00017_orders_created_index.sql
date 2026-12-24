-- +goose Up
CREATE INDEX IF NOT EXISTS idx_orders_created ON orders.orders (created_at DESC, order_id DESC);

-- +goose Down
DROP INDEX IF EXISTS orders.idx_orders_created;
