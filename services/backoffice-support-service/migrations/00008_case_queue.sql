-- +goose Up
ALTER TABLE support.exception_cases ALTER COLUMN case_id TYPE VARCHAR(160);

-- +goose Down
ALTER TABLE support.exception_cases ALTER COLUMN case_id TYPE VARCHAR(64);
