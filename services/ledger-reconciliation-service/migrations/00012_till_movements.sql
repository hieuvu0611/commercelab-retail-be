-- +goose Up
ALTER TABLE ledger.payment_movements
    DROP CONSTRAINT payment_movements_channel_check,
    ADD CONSTRAINT payment_movements_channel_check CHECK (channel IN ('GATEWAY', 'CARRIER', 'TILL'));

INSERT INTO ledger.payment_movements (movement_id, kind, channel, order_id, amount_vnd, occurred_at, entry_id)
SELECT e.entry_id, 'COLLECTION', 'TILL', e.reference_id, p.amount_vnd, e.posted_at, e.entry_id
FROM ledger.journal_entries e
JOIN ledger.ledger_postings p ON p.entry_id = e.entry_id AND p.account_code = '1111' AND p.direction = 'DEBIT'
WHERE e.event_type = 'POS_SALE_COMPLETED'
ON CONFLICT (movement_id) DO NOTHING;

-- +goose Down
DELETE FROM ledger.payment_movements WHERE channel = 'TILL';
ALTER TABLE ledger.payment_movements
    DROP CONSTRAINT payment_movements_channel_check,
    ADD CONSTRAINT payment_movements_channel_check CHECK (channel IN ('GATEWAY', 'CARRIER'));
