-- +goose Up
CREATE TABLE ledger.payment_movements (
    movement_id         VARCHAR(64) PRIMARY KEY,
    kind                VARCHAR(16) NOT NULL CHECK (kind IN ('COLLECTION', 'REFUND')),
    channel             VARCHAR(16) NOT NULL CHECK (channel IN ('GATEWAY', 'CARRIER')),
    order_id            VARCHAR(64) NOT NULL,
    amount_vnd          BIGINT NOT NULL CHECK (amount_vnd > 0),
    occurred_at         TIMESTAMPTZ NOT NULL,
    entry_id            VARCHAR(64) NOT NULL REFERENCES ledger.journal_entries (entry_id),
    matched_batch_id    VARCHAR(64) NOT NULL DEFAULT '',
    matched_line_number INT NOT NULL DEFAULT 0,
    written_off_case_id VARCHAR(64) NOT NULL DEFAULT ''
);
CREATE INDEX idx_payment_movements_order ON ledger.payment_movements (order_id);
CREATE INDEX idx_payment_movements_open ON ledger.payment_movements (channel, occurred_at) WHERE matched_batch_id = '';
INSERT INTO ledger.payment_movements (movement_id, kind, channel, order_id, amount_vnd, occurred_at, entry_id)
SELECT e.entry_id, 'COLLECTION', 'GATEWAY', e.reference_id, p.amount_vnd, e.posted_at, e.entry_id
FROM ledger.journal_entries e
JOIN ledger.ledger_postings p ON p.entry_id = e.entry_id AND p.account_code = '1120' AND p.direction = 'DEBIT'
WHERE e.event_type = 'POS_SALE_COMPLETED';

-- +goose Down
DROP TABLE IF EXISTS ledger.payment_movements;
