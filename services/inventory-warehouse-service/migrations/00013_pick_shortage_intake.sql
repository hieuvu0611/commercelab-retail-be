-- +goose Up
CREATE TABLE IF NOT EXISTS inventory.pick_shortage_intake (
    id           BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK (id),
    activated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
INSERT INTO inventory.pick_shortage_intake DEFAULT VALUES ON CONFLICT (id) DO NOTHING;

-- +goose Down
DROP TABLE IF EXISTS inventory.pick_shortage_intake;
