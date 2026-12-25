-- +goose Up
ALTER TABLE ledger.reconciliation_cases ADD COLUMN action_due_at TIMESTAMPTZ;

-- +goose Down
ALTER TABLE ledger.reconciliation_cases DROP COLUMN action_due_at;
