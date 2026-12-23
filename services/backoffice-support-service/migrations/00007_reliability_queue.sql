-- +goose Up
ALTER TABLE support.reliability_runs DROP CONSTRAINT IF EXISTS reliability_runs_status_check;
ALTER TABLE support.reliability_runs
    ADD CONSTRAINT reliability_runs_status_check CHECK (status IN ('QUEUED', 'RUNNING', 'PASSED', 'FAILED', 'ERROR'));
CREATE UNIQUE INDEX IF NOT EXISTS uq_reliability_runs_queued ON support.reliability_runs ((1)) WHERE status = 'QUEUED';

CREATE TABLE IF NOT EXISTS support.reliability_runner (
    runner_key   VARCHAR(16)  PRIMARY KEY,
    target       VARCHAR(255) NOT NULL,
    commit_sha   VARCHAR(64),
    capabilities JSONB        NOT NULL DEFAULT '[]'::jsonb,
    last_seen_at TIMESTAMPTZ  NOT NULL DEFAULT NOW()
);

-- +goose Down
DROP TABLE IF EXISTS support.reliability_runner;
DROP INDEX IF EXISTS support.uq_reliability_runs_queued;
DELETE FROM support.reliability_runs WHERE status = 'QUEUED';
ALTER TABLE support.reliability_runs DROP CONSTRAINT IF EXISTS reliability_runs_status_check;
ALTER TABLE support.reliability_runs
    ADD CONSTRAINT reliability_runs_status_check CHECK (status IN ('RUNNING', 'PASSED', 'FAILED', 'ERROR'));
