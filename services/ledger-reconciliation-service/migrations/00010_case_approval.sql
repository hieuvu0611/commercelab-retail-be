-- +goose Up
ALTER TABLE ledger.reconciliation_cases DROP CONSTRAINT reconciliation_cases_status_check;
ALTER TABLE ledger.reconciliation_cases
    ADD CONSTRAINT reconciliation_cases_status_check CHECK (status IN ('OPEN', 'PENDING_APPROVAL', 'RESOLVED', 'ESCALATED', 'CLOSED')),
    ADD COLUMN proposed_by VARCHAR(64) NOT NULL DEFAULT '',
    ADD COLUMN proposed_at TIMESTAMPTZ,
    ADD COLUMN evidence_reference TEXT NOT NULL DEFAULT '',
    ADD COLUMN compensating_account VARCHAR(32) NOT NULL DEFAULT '',
    ADD COLUMN write_off BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN rejection_notes TEXT NOT NULL DEFAULT '';

-- +goose Down
UPDATE ledger.reconciliation_cases SET status = 'OPEN' WHERE status = 'PENDING_APPROVAL';
ALTER TABLE ledger.reconciliation_cases DROP CONSTRAINT reconciliation_cases_status_check;
ALTER TABLE ledger.reconciliation_cases
    ADD CONSTRAINT reconciliation_cases_status_check CHECK (status IN ('OPEN', 'RESOLVED', 'ESCALATED', 'CLOSED')),
    DROP COLUMN proposed_by,
    DROP COLUMN proposed_at,
    DROP COLUMN evidence_reference,
    DROP COLUMN compensating_account,
    DROP COLUMN write_off,
    DROP COLUMN rejection_notes;
