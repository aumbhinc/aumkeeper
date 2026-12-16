-- Targets (#465). An owner or admin sets a number for a measure the reports
-- already compute (net sales, net collections) over a period. The actual is
-- never stored: it is read from the report for the same period. One target
-- per measure and period, so saving twice never duplicates. An approved
-- target changes only through a recorded revision.
CREATE TABLE workspace_targets (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    measure TEXT NOT NULL CHECK (measure IN ('sales', 'collected')),
    baseline_cents BIGINT CHECK (baseline_cents IS NULL OR baseline_cents >= 0),
    target_cents BIGINT NOT NULL CHECK (target_cents > 0),
    budget_cents BIGINT CHECK (budget_cents IS NULL OR budget_cents >= 0),
    period_start DATE NOT NULL,
    period_end DATE NOT NULL,
    owner_user_id BIGINT REFERENCES users(id) ON DELETE SET NULL,
    status TEXT NOT NULL DEFAULT 'draft' CHECK (status IN ('draft', 'approved')),
    approved_by BIGINT REFERENCES users(id) ON DELETE SET NULL,
    approved_at TIMESTAMPTZ,
    created_by BIGINT REFERENCES users(id) ON DELETE SET NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CHECK (period_end >= period_start),
    CHECK (status = 'draft' OR approved_at IS NOT NULL),
    UNIQUE (workspace_id, measure, period_start, period_end)
);
CREATE INDEX workspace_targets_workspace_idx ON workspace_targets(workspace_id, period_end DESC, id);

-- Every approval and every change to an approved target, with who and why.
CREATE TABLE workspace_target_changes (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    target_id BIGINT NOT NULL REFERENCES workspace_targets(id) ON DELETE CASCADE,
    action TEXT NOT NULL CHECK (action IN ('created', 'approved', 'revised')),
    changed_by BIGINT REFERENCES users(id) ON DELETE SET NULL,
    old_target_cents BIGINT,
    new_target_cents BIGINT NOT NULL,
    old_budget_cents BIGINT,
    new_budget_cents BIGINT,
    reason TEXT NOT NULL DEFAULT '' CHECK (char_length(reason) <= 500),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX workspace_target_changes_target_idx ON workspace_target_changes(workspace_id, target_id, id);
