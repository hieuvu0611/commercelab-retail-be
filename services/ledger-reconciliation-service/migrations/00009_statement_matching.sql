-- +goose Up
ALTER TABLE ledger.settlement_batches ADD COLUMN source VARCHAR(16) NOT NULL DEFAULT 'GATEWAY' CHECK (source IN ('GATEWAY', 'CARRIER'));
ALTER TABLE ledger.reconciliation_cases
    ADD COLUMN kind VARCHAR(16) NOT NULL DEFAULT 'AMOUNT_MISMATCH' CHECK (kind IN ('AMOUNT_MISMATCH', 'EXTRA', 'DUPLICATE', 'MISSING')),
    ADD COLUMN movement_id VARCHAR(64) NOT NULL DEFAULT '';
ALTER TABLE ledger.reconciliation_cases DROP CONSTRAINT uq_reconciliation_cases_batch_line;
CREATE UNIQUE INDEX uq_reconciliation_cases_batch_line ON ledger.reconciliation_cases (batch_id, line_number) WHERE line_number > 0;

-- +goose Down
DROP INDEX IF EXISTS ledger.uq_reconciliation_cases_batch_line;
DELETE FROM ledger.reconciliation_cases WHERE line_number = 0;
ALTER TABLE ledger.reconciliation_cases ADD CONSTRAINT uq_reconciliation_cases_batch_line UNIQUE (batch_id, line_number);
ALTER TABLE ledger.reconciliation_cases DROP COLUMN movement_id, DROP COLUMN kind;
ALTER TABLE ledger.settlement_batches DROP COLUMN source;
