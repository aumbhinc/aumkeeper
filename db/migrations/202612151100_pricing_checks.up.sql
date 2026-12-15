-- Pricing checks (#386): a member starts three cost and demand checks from
-- a pricing scenario. The scenario is copied into the row when the checks
-- start (price_cents .. units) and the app never changes those columns, so
-- later edits elsewhere cannot move the numbers being checked. A price
-- being tried (test_price_cents) is kept apart from the plan price, which
-- changes only when the member confirms the update.
CREATE TABLE IF NOT EXISTS pricing_checks (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    created_by BIGINT REFERENCES users(id) ON DELETE SET NULL,
    created_email TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    -- A one-time key from the start form: submitting it twice starts one set of checks.
    start_token TEXT NOT NULL DEFAULT '' CHECK (char_length(start_token) <= 64),
    label TEXT NOT NULL DEFAULT '' CHECK (char_length(label) <= 120),

    -- Snapshot of the selected scenario, in cents and whole units.
    price_cents BIGINT NOT NULL CHECK (price_cents > 0 AND price_cents <= 100000000),
    unit_cost_cents BIGINT NOT NULL CHECK (unit_cost_cents >= 0 AND unit_cost_cents <= 100000000),
    fixed_cents BIGINT NOT NULL CHECK (fixed_cents >= 0 AND fixed_cents <= 100000000000),
    units BIGINT NOT NULL CHECK (units > 0 AND units <= 10000000),

    -- Step 1: verify costs.
    costs_verified_at TIMESTAMPTZ,
    costs_note TEXT NOT NULL DEFAULT '' CHECK (char_length(costs_note) <= 300),
    -- Step 2: test a price (exploration only; not the plan).
    test_price_cents BIGINT CHECK (test_price_cents > 0 AND test_price_cents <= 100000000),
    test_saved_at TIMESTAMPTZ,
    -- Step 3: compare demand with break-even.
    compared_at TIMESTAMPTZ,
    -- Step 4: record the decision.
    decision TEXT CHECK (decision IN ('keep', 'change', 'rework')),
    decision_note TEXT NOT NULL DEFAULT '' CHECK (char_length(decision_note) <= 300),
    decided_at TIMESTAMPTZ,

    -- The plan's price: starts as the snapshot price and moves to the tested
    -- price only on an explicit, confirmed update.
    plan_price_cents BIGINT NOT NULL CHECK (plan_price_cents > 0 AND plan_price_cents <= 100000000),
    plan_updated_at TIMESTAMPTZ,
    plan_updated_by BIGINT REFERENCES users(id) ON DELETE SET NULL,

    CHECK ((decision IS NULL) = (decided_at IS NULL))
);
CREATE INDEX IF NOT EXISTS idx_pricing_checks_workspace ON pricing_checks(workspace_id, id DESC);
CREATE UNIQUE INDEX IF NOT EXISTS idx_pricing_checks_token ON pricing_checks(workspace_id, start_token) WHERE start_token <> '';
