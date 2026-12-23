-- +goose Up
ALTER TABLE iam.users ADD COLUMN must_change_password BOOLEAN NOT NULL DEFAULT FALSE;
ALTER TABLE iam.role_grant_requests ADD COLUMN action VARCHAR(24) NOT NULL DEFAULT 'GRANT'
    CHECK (action IN ('GRANT', 'PASSWORD_RESET', 'REACTIVATE'));
ALTER TABLE iam.role_grant_requests ADD COLUMN password_hash TEXT;

-- +goose Down
ALTER TABLE iam.role_grant_requests DROP COLUMN password_hash;
ALTER TABLE iam.role_grant_requests DROP COLUMN action;
ALTER TABLE iam.users DROP COLUMN must_change_password;
