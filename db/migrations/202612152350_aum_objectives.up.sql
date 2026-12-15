-- Durable multi-step objectives for Aum (#641). An objective is a plan of
-- tasks with dependencies. Each task runs one registered tool through the
-- existing executor (aum_executions) under the key aumobj-<objective>-<ref>,
-- so a task dispatched twice, or resumed after a restart, cannot repeat a
-- side effect: the executor's idempotency record answers the second call.
-- This table set only keeps the plan, the order and the progress.
CREATE TABLE aum_objectives (
    id bigserial PRIMARY KEY,
    workspace_id bigint NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    requested_by bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    idempotency_key text NOT NULL CHECK (length(idempotency_key) BETWEEN 8 AND 100),
    plan_hash text NOT NULL,
    title text NOT NULL CHECK (length(title) BETWEEN 1 AND 120),
    status text NOT NULL DEFAULT 'running' CHECK (status IN ('running', 'succeeded', 'failed', 'cancelled')),
    max_parallel integer NOT NULL DEFAULT 2 CHECK (max_parallel BETWEEN 1 AND 8),
    -- Times a person had to step in: approvals, rejections, cancels.
    interventions integer NOT NULL DEFAULT 0 CHECK (interventions >= 0),
    created_at timestamptz NOT NULL DEFAULT NOW(),
    updated_at timestamptz NOT NULL DEFAULT NOW(),
    finished_at timestamptz,
    UNIQUE (workspace_id, idempotency_key),
    UNIQUE (workspace_id, id)
);
CREATE INDEX idx_aum_objectives_workspace ON aum_objectives(workspace_id, created_at DESC);
CREATE INDEX idx_aum_objectives_open ON aum_objectives(updated_at) WHERE status = 'running';

CREATE TABLE aum_objective_tasks (
    id bigserial PRIMARY KEY,
    objective_id bigint NOT NULL,
    workspace_id bigint NOT NULL,
    seq integer NOT NULL CHECK (seq >= 0),
    ref text NOT NULL CHECK (ref ~ '^[a-z][a-z0-9_]{0,39}$'),
    -- tool is empty for an approval step: it finishes only when a person
    -- approves it.
    tool text NOT NULL DEFAULT '' CHECK (tool = '' OR tool ~ '^[a-z][a-z0-9_]{0,63}$'),
    input jsonb NOT NULL DEFAULT '{}'::jsonb,
    deps text[] NOT NULL DEFAULT '{}',
    status text NOT NULL DEFAULT 'pending' CHECK (status IN
        ('pending', 'running', 'awaiting_approval', 'succeeded', 'failed', 'skipped', 'cancelled')),
    attempts integer NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    max_attempts integer NOT NULL DEFAULT 3 CHECK (max_attempts BETWEEN 1 AND 5),
    not_before timestamptz NOT NULL DEFAULT NOW(),
    lease_until timestamptz,
    output jsonb,
    error text NOT NULL DEFAULT '',
    verified boolean NOT NULL DEFAULT false,
    created_at timestamptz NOT NULL DEFAULT NOW(),
    updated_at timestamptz NOT NULL DEFAULT NOW(),
    finished_at timestamptz,
    UNIQUE (objective_id, ref),
    FOREIGN KEY (workspace_id, objective_id) REFERENCES aum_objectives(workspace_id, id) ON DELETE CASCADE
);
CREATE INDEX idx_aum_objective_tasks_objective ON aum_objective_tasks(objective_id, seq);
CREATE INDEX idx_aum_objective_tasks_leases ON aum_objective_tasks(lease_until) WHERE status = 'running';

-- Append-only audit trail of each objective's life.
CREATE TABLE aum_objective_events (
    id bigserial PRIMARY KEY,
    objective_id bigint NOT NULL,
    workspace_id bigint NOT NULL,
    actor_id bigint REFERENCES users(id) ON DELETE SET NULL,
    task_ref text NOT NULL DEFAULT '',
    event text NOT NULL CHECK (event IN ('created', 'dispatched', 'succeeded', 'retry_scheduled', 'failed', 'skipped',
        'recovered', 'released', 'awaiting_approval', 'approved', 'rejected', 'cancelled', 'late_result',
        'objective_succeeded', 'objective_failed')),
    detail text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT NOW(),
    FOREIGN KEY (workspace_id, objective_id) REFERENCES aum_objectives(workspace_id, id) ON DELETE CASCADE
);
CREATE INDEX idx_aum_objective_events_objective ON aum_objective_events(objective_id, id);
