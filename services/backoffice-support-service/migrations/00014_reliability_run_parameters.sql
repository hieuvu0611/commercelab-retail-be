-- +goose Up
ALTER TABLE support.reliability_runs ADD COLUMN IF NOT EXISTS params JSONB NOT NULL DEFAULT '{}'::jsonb;

-- +goose Down
ALTER TABLE support.reliability_runs DROP COLUMN IF EXISTS params;
