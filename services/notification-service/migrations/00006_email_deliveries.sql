-- +goose Up
CREATE TABLE IF NOT EXISTS notifications.email_deliveries (
    event_id        VARCHAR(128) NOT NULL,
    recipient_id    VARCHAR(64)  NOT NULL,
    subject         TEXT         NOT NULL,
    body            TEXT         NOT NULL,
    status          VARCHAR(16)  NOT NULL DEFAULT 'PENDING' CHECK (status IN ('PENDING', 'SENT', 'SKIPPED', 'FAILED')),
    attempts        INT          NOT NULL DEFAULT 0,
    next_attempt_at TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    created_at      TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    PRIMARY KEY (event_id, recipient_id)
);
CREATE INDEX IF NOT EXISTS idx_email_deliveries_due ON notifications.email_deliveries (next_attempt_at) WHERE status = 'PENDING';

-- +goose Down
DROP TABLE IF EXISTS notifications.email_deliveries;
