-- +goose Up
CREATE TABLE iam.role_grant_requests (
    request_id      VARCHAR(64) PRIMARY KEY,
    target_user_id  VARCHAR(64) NOT NULL REFERENCES iam.users (id),
    grants          JSONB NOT NULL,
    reason          TEXT NOT NULL,
    maker_user_id   VARCHAR(64) NOT NULL,
    checker_user_id VARCHAR(64),
    decision_note   TEXT NOT NULL DEFAULT '',
    status          VARCHAR(16) NOT NULL DEFAULT 'PENDING' CHECK (status IN ('PENDING', 'APPROVED', 'REJECTED', 'CLOSED')),
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    decided_at      TIMESTAMPTZ,
    CONSTRAINT chk_grant_maker_not_checker CHECK (checker_user_id IS NULL OR checker_user_id <> maker_user_id)
);
CREATE UNIQUE INDEX uq_grant_request_pending ON iam.role_grant_requests (target_user_id) WHERE status = 'PENDING';
CREATE TABLE iam.approver_bootstrap (id INT PRIMARY KEY CHECK (id = 1), used_at TIMESTAMPTZ NOT NULL DEFAULT NOW());
-- +goose Down
DROP TABLE iam.approver_bootstrap;
DROP TABLE iam.role_grant_requests;
