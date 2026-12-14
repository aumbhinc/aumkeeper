-- Standing delegation (#695). The owner lets Aum carry out low-risk,
-- routine actions within limits; everything else still goes to the owner.
-- Default deny: a workspace with no policy rows delegates nothing.
--
-- Policies are never edited in place. Changing one revokes it and adds a
-- new row, so the table is its own history. Only the closed list of
-- delegable kinds can be stored, and high-authority kinds are refused here
-- as well as in code, so no path can store a policy for anything else.
CREATE TABLE delegation_policies (
    id bigserial PRIMARY KEY,
    workspace_id bigint NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    action_kind text NOT NULL CHECK (action_kind ~ '^[a-z][a-z0-9_]{0,47}(\.[a-z0-9_]{1,47})?$'
        -- Closed allowlist, the same as domain.DelegableKinds.
        AND split_part(action_kind, '.', 1) IN ('reorder', 'supplier_payment', 'customer_reminder')
        -- Extra guard: the roots of domain.IsHighAuthority, anywhere in the kind.
        AND action_kind !~ '(policy|major_spend|payroll|employ|legal)'),
    scope text NOT NULL DEFAULT '' CHECK (length(scope) <= 64),
    per_action_limit_cents bigint NOT NULL CHECK (per_action_limit_cents >= 0),
    budget_cents bigint NOT NULL CHECK (budget_cents >= per_action_limit_cents),
    budget_period text NOT NULL CHECK (budget_period IN ('day', 'week', 'month')),
    expires_at timestamptz NOT NULL,
    created_by bigint REFERENCES users(id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL DEFAULT NOW(),
    revoked_at timestamptz,
    revoked_by bigint REFERENCES users(id) ON DELETE SET NULL,
    CHECK (expires_at > created_at)
);
-- At most one live policy per kind and scope.
CREATE UNIQUE INDEX delegation_policies_live ON delegation_policies(workspace_id, action_kind, scope) WHERE revoked_at IS NULL;
CREATE INDEX delegation_policies_workspace ON delegation_policies(workspace_id, action_kind, id DESC);

-- The emergency pause. Taking the row lock FOR SHARE while deciding means
-- that once a pause commits, no decision still in flight can allow.
CREATE TABLE delegation_settings (
    workspace_id bigint PRIMARY KEY REFERENCES workspaces(id) ON DELETE CASCADE,
    paused boolean NOT NULL DEFAULT false,
    changed_by bigint REFERENCES users(id) ON DELETE SET NULL,
    changed_at timestamptz NOT NULL DEFAULT NOW()
);

-- Spending per kind, scope, budget period and period start. Keyed by kind
-- and scope rather than policy, so replacing a policy with the same period
-- mid-period does not reset what was spent. Changing the period itself
-- (day to week, say) starts a fresh spend row for the new period.
-- Increments are conditional (spent + amount <= budget) under the row lock.
CREATE TABLE delegation_spend (
    workspace_id bigint NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    action_kind text NOT NULL,
    scope text NOT NULL,
    budget_period text NOT NULL,
    period_start date NOT NULL,
    spent_cents bigint NOT NULL CHECK (spent_cents >= 0),
    PRIMARY KEY (workspace_id, action_kind, scope, budget_period, period_start)
);

-- Every decision, allowed, escalated or denied. request_key makes a
-- decision final: a replay returns the stored decision, spends nothing and
-- never authorises another execution. An escalated or denied key stays
-- that way; after the owner changes policy, callers use a new key.
CREATE TABLE delegation_decisions (
    id bigserial PRIMARY KEY,
    workspace_id bigint NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    request_key text NOT NULL CHECK (length(request_key) BETWEEN 1 AND 128),
    actor_user_id bigint REFERENCES users(id) ON DELETE SET NULL,
    action_kind text NOT NULL,
    scope text NOT NULL,
    amount_cents bigint NOT NULL,
    outcome text NOT NULL CHECK (outcome IN ('allowed', 'escalated', 'denied')),
    reason text NOT NULL,
    policy_id bigint REFERENCES delegation_policies(id) ON DELETE SET NULL,
    period_start date,
    replays integer NOT NULL DEFAULT 0,
    decided_at timestamptz NOT NULL DEFAULT NOW(),
    UNIQUE (workspace_id, request_key)
);
CREATE INDEX delegation_decisions_recent ON delegation_decisions(workspace_id, id DESC);
