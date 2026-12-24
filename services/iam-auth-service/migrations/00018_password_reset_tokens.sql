-- +goose Up
CREATE TABLE IF NOT EXISTS iam.password_reset_tokens (
    token_hash VARCHAR(64) PRIMARY KEY,
    user_id    VARCHAR(64) NOT NULL REFERENCES iam.users(id) ON DELETE CASCADE,
    expires_at TIMESTAMPTZ NOT NULL,
    used_at    TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS idx_password_reset_tokens_user ON iam.password_reset_tokens (user_id);

-- +goose Down
DROP TABLE IF EXISTS iam.password_reset_tokens;
