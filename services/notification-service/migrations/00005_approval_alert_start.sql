-- +goose Up
CREATE TABLE notifications.approval_alert_start (
    id         SMALLINT PRIMARY KEY CHECK (id = 1),
    started_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
INSERT INTO notifications.approval_alert_start (id) VALUES (1);
-- +goose Down
DROP TABLE notifications.approval_alert_start;
