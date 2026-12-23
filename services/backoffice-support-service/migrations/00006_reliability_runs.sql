-- +goose Up
CREATE TABLE IF NOT EXISTS support.reliability_runs (
    run_id      VARCHAR(64)  PRIMARY KEY,
    scenario_id VARCHAR(64)  NOT NULL,
    status      VARCHAR(16)  NOT NULL CHECK (status IN ('RUNNING', 'PASSED', 'FAILED', 'ERROR')),
    progress    INTEGER      NOT NULL DEFAULT 0 CHECK (progress BETWEEN 0 AND 100),
    target      VARCHAR(255) NOT NULL,
    commit_sha  VARCHAR(64),
    note        TEXT,
    metrics     JSONB        NOT NULL DEFAULT '{}'::jsonb,
    checks      JSONB        NOT NULL DEFAULT '[]'::jsonb,
    started_at  TIMESTAMPTZ  NOT NULL DEFAULT NOW(),
    updated_at  TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_reliability_runs_scenario ON support.reliability_runs (scenario_id, started_at DESC);

-- +goose Down
DROP TABLE IF EXISTS support.reliability_runs;
