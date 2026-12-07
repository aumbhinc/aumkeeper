-- One row per workspace: its plan and billing state. Status names match
-- Stripe's (trialing, active, past_due, canceled). Billing will add the
-- Stripe customer and subscription IDs.
CREATE TABLE IF NOT EXISTS subscriptions (
    workspace_id BIGINT PRIMARY KEY REFERENCES workspaces(id) ON DELETE CASCADE,
    status TEXT NOT NULL DEFAULT 'trialing'
        CHECK (status IN ('trialing', 'active', 'past_due', 'canceled')),
    plan TEXT NOT NULL DEFAULT 'trial',
    trial_ends_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT subscriptions_trial_has_end CHECK (status <> 'trialing' OR trial_ends_at IS NOT NULL)
);

CREATE INDEX IF NOT EXISTS idx_subscriptions_status ON subscriptions(status, trial_ends_at);

-- Workspaces that exist today get a full 14-day trial from now, so no
-- current user is locked out by this change.
INSERT INTO subscriptions (workspace_id, status, plan, trial_ends_at)
SELECT id, 'trialing', 'trial', NOW() + INTERVAL '14 days' FROM workspaces
ON CONFLICT (workspace_id) DO NOTHING;
