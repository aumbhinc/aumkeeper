-- Durable record of every tool Aum runs (#641). One row per
-- (workspace, idempotency key): a retry with the same key returns the
-- stored result instead of running the tool again, and a key reused with
-- different input is refused. 'running' rows hold a lease; a row whose
-- lease ran out was interrupted (a crash or restart) and is either resumed
-- (tools that are safe to run again) or marked failed, never reported as
-- done. Model output never reaches SQL: tools call the canonical services.
CREATE TABLE aum_executions (
    id bigserial PRIMARY KEY,
    workspace_id bigint NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    requested_by bigint REFERENCES users(id) ON DELETE SET NULL,
    tool text NOT NULL CHECK (tool ~ '^[a-z][a-z0-9_]{0,63}$'),
    idempotency_key text NOT NULL CHECK (length(idempotency_key) BETWEEN 8 AND 128),
    input_hash text NOT NULL,
    input jsonb NOT NULL,
    status text NOT NULL DEFAULT 'running' CHECK (status IN ('running', 'succeeded', 'failed', 'cancelled')),
    attempts integer NOT NULL DEFAULT 1 CHECK (attempts >= 1),
    lease_until timestamptz NOT NULL,
    output jsonb,
    error text NOT NULL DEFAULT '',
    retryable boolean NOT NULL DEFAULT false,
    verified boolean NOT NULL DEFAULT false,
    created_at timestamptz NOT NULL DEFAULT NOW(),
    updated_at timestamptz NOT NULL DEFAULT NOW(),
    finished_at timestamptz,
    UNIQUE (workspace_id, idempotency_key)
);
CREATE INDEX idx_aum_executions_workspace ON aum_executions(workspace_id, created_at DESC);
CREATE INDEX idx_aum_executions_running ON aum_executions(lease_until) WHERE status = 'running';

-- Append-only audit trail of each execution's life.
CREATE TABLE aum_execution_events (
    id bigserial PRIMARY KEY,
    execution_id bigint NOT NULL REFERENCES aum_executions(id) ON DELETE CASCADE,
    workspace_id bigint NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    actor_id bigint REFERENCES users(id) ON DELETE SET NULL,
    event text NOT NULL CHECK (event IN ('started', 'replayed', 'resumed', 'succeeded', 'failed', 'interrupted', 'cancelled', 'late_result')),
    detail text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT NOW()
);
CREATE INDEX idx_aum_execution_events_execution ON aum_execution_events(execution_id, id);
