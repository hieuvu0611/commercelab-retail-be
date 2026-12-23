-- +goose Up
INSERT INTO payments.outbox_events (event_id, event_type, aggregate_type, aggregate_id, payload, occurred_at)
SELECT 'bf-' || o.event_id, o.event_type, 'PaymentBackfill', o.aggregate_id,
       o.payload || jsonb_build_object('paymentMethod', CASE WHEN a.payment_method = 'COD' THEN 'COD' ELSE 'PREPAID' END),
       o.occurred_at
FROM payments.outbox_events o
JOIN payments.payment_attempts a ON a.order_id = o.aggregate_id
WHERE o.aggregate_type = 'Payment'
  AND o.event_type IN ('payment.captured.v1', 'payment.refunded.v1')
  AND NOT o.payload ? 'paymentMethod'
ORDER BY o.id
ON CONFLICT (event_id) DO NOTHING;

-- +goose Down
DELETE FROM payments.outbox_events WHERE aggregate_type = 'PaymentBackfill';
