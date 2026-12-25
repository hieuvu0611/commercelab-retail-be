-- +goose Up
ALTER TABLE orders.orders ADD COLUMN IF NOT EXISTS confirmed_at TIMESTAMPTZ;

UPDATE orders.orders o
SET confirmed_at = COALESCE(
    (SELECT MIN(e.occurred_at) FROM orders.outbox_events e
     WHERE e.aggregate_id = o.order_id AND e.event_type IN ('order.confirmed.v1', 'pos.sale.completed')),
    CASE WHEN o.status IN ('CONFIRMED', 'IN_FULFILLMENT', 'PARTIALLY_DELIVERED', 'DELIVERED', 'CANCEL_REQUESTED', 'DELIVERY_COMPLETE')
        THEN o.updated_at END
);

-- +goose Down
ALTER TABLE orders.orders DROP COLUMN IF EXISTS confirmed_at;
