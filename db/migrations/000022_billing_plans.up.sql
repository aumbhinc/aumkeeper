-- Two plans: Standard ($69/month, self-serve) and Specialist ($2,000/month
-- per location, with an on-site product specialist). Either can be paid
-- by card through Stripe, or ordered and paid in person.

ALTER TABLE subscriptions ADD COLUMN IF NOT EXISTS locations INTEGER NOT NULL DEFAULT 1;
ALTER TABLE subscriptions DROP CONSTRAINT IF EXISTS subscriptions_locations_check;
ALTER TABLE subscriptions ADD CONSTRAINT subscriptions_locations_check CHECK (locations BETWEEN 1 AND 500);
ALTER TABLE subscriptions ADD COLUMN IF NOT EXISTS payment_method TEXT NOT NULL DEFAULT 'card';
ALTER TABLE subscriptions DROP CONSTRAINT IF EXISTS subscriptions_payment_method_check;
ALTER TABLE subscriptions ADD CONSTRAINT subscriptions_payment_method_check
    CHECK (payment_method IN ('card', 'in_person'));
-- In-person plans are paid up to this day (inclusive). After it the plan
-- is past due for 14 days, then ends. NULL for card plans (Stripe decides).
ALTER TABLE subscriptions ADD COLUMN IF NOT EXISTS paid_through DATE;

-- Orders for a plan paid in person. Staff at AumKeeper confirm payment
-- and activate the plan.
CREATE TABLE IF NOT EXISTS plan_orders (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    plan TEXT NOT NULL CHECK (plan IN ('standard', 'specialist')),
    locations INTEGER NOT NULL DEFAULT 1 CHECK (locations BETWEEN 1 AND 500),
    contact_name TEXT NOT NULL CHECK (contact_name <> ''),
    contact_phone TEXT NOT NULL DEFAULT '',
    notes TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'activated', 'cancelled')),
    created_by BIGINT REFERENCES users(id) ON DELETE SET NULL,
    created_by_email TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    months_paid INTEGER CHECK (months_paid BETWEEN 1 AND 24),
    activated_at TIMESTAMPTZ,
    activated_by_email TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_plan_orders_status ON plan_orders(status, created_at);
-- At most one open order per workspace.
CREATE UNIQUE INDEX IF NOT EXISTS idx_plan_orders_one_pending
    ON plan_orders(workspace_id) WHERE status = 'pending';
