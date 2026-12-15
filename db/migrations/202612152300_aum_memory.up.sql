-- Business memory for Aum (#642): objectives, preferences, decisions,
-- policies, projects and outcomes that a business wants Aum to remember.
-- Every row belongs to one workspace. user_id NULL means the memory is
-- shared with the whole business (only owners and admins write those);
-- user_id set means it is private to that person. Aum may only propose a
-- memory ('proposed'); a person confirms it before it is used. A correction
-- adds a new row that supersedes the old one, so provenance is kept until
-- the memory is forgotten, which deletes the whole chain. expires_at drives
-- retention: expired rows are purged.
CREATE TABLE aum_memories (
    id bigserial PRIMARY KEY,
    workspace_id bigint NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    user_id bigint REFERENCES users(id) ON DELETE CASCADE,
    kind text NOT NULL CHECK (kind IN ('objective', 'preference', 'decision', 'policy', 'project', 'outcome')),
    content text NOT NULL CHECK (length(content) BETWEEN 1 AND 1000),
    source text NOT NULL CHECK (source IN ('person', 'aum')),
    source_ref text NOT NULL DEFAULT '' CHECK (length(source_ref) <= 200),
    created_by bigint REFERENCES users(id) ON DELETE SET NULL,
    status text NOT NULL DEFAULT 'active' CHECK (status IN ('proposed', 'active', 'superseded')),
    supersedes bigint REFERENCES aum_memories(id) ON DELETE SET NULL,
    expires_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT NOW(),
    updated_at timestamptz NOT NULL DEFAULT NOW(),
    -- basis separates what a person states as so from what they only
    -- assume; Aum shows the difference whenever it uses a memory.
    basis text NOT NULL DEFAULT 'stated' CHECK (basis IN ('stated', 'assumption')),
    -- An objective may carry one number Aum can compare records with.
    -- target_gross_margin_bps is a gross margin goal in basis points
    -- (4000 is 40%).
    metric text CHECK (metric IN ('target_gross_margin_bps')),
    metric_value bigint,
    CONSTRAINT aum_memories_metric_pair CHECK ((metric IS NULL) = (metric_value IS NULL)),
    CONSTRAINT aum_memories_metric_kind CHECK (metric IS NULL OR kind = 'objective'),
    CONSTRAINT aum_memories_metric_range CHECK (metric IS DISTINCT FROM 'target_gross_margin_bps'
        OR metric_value BETWEEN 1 AND 9999)
);
CREATE INDEX idx_aum_memories_workspace ON aum_memories(workspace_id, status, created_at DESC);
CREATE INDEX idx_aum_memories_supersedes ON aum_memories(supersedes) WHERE supersedes IS NOT NULL;
CREATE INDEX idx_aum_memories_expiry ON aum_memories(expires_at) WHERE expires_at IS NOT NULL;

-- The outcome ledger (#652): what happened to one product's profit after a
-- decision. The server fills it from the business's own orders, comparing
-- the days before the decision with the same number of days from it. The
-- constraints make a made-up result impossible: only a measured row may
-- hold figures, and the change must equal after minus baseline. The profit
-- is an estimate (catalog cost captured at each sale), never reconciled.
CREATE TABLE aum_outcomes (
    id bigserial PRIMARY KEY,
    workspace_id bigint NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    memory_id bigint NOT NULL REFERENCES aum_memories(id) ON DELETE CASCADE,
    product_id bigint NOT NULL REFERENCES products(id) ON DELETE CASCADE,
    decision_date date NOT NULL,
    window_days integer NOT NULL CHECK (window_days BETWEEN 1 AND 90),
    status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'measured', 'unverifiable')),
    reason text NOT NULL DEFAULT '',
    profit_basis text NOT NULL DEFAULT 'estimated' CHECK (profit_basis = 'estimated'),
    baseline_profit_cents bigint,
    after_profit_cents bigint,
    change_cents bigint,
    baseline_units bigint,
    after_units bigint,
    created_by bigint REFERENCES users(id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL DEFAULT NOW(),
    measured_at timestamptz,
    CONSTRAINT aum_outcomes_figures_only_when_measured CHECK (
        (status = 'measured' AND baseline_profit_cents IS NOT NULL AND after_profit_cents IS NOT NULL
            AND change_cents = after_profit_cents - baseline_profit_cents)
        OR (status <> 'measured' AND baseline_profit_cents IS NULL AND after_profit_cents IS NULL AND change_cents IS NULL)),
    CONSTRAINT aum_outcomes_one_per_decision UNIQUE (memory_id, product_id)
);
CREATE INDEX idx_aum_outcomes_workspace ON aum_outcomes(workspace_id, created_at DESC);
