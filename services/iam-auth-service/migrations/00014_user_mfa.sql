-- +goose Up
CREATE TABLE IF NOT EXISTS iam.user_mfa (
    user_id         VARCHAR(64) PRIMARY KEY REFERENCES iam.users(id) ON DELETE CASCADE,
    sealed_secret   TEXT        NOT NULL,
    enabled_at      TIMESTAMPTZ,
    last_step       BIGINT      NOT NULL DEFAULT 0,
    recovery_hashes TEXT[]      NOT NULL DEFAULT '{}',
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- +goose Down
DROP TABLE IF EXISTS iam.user_mfa;
