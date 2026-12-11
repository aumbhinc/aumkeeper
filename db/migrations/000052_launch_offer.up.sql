-- Launch offer: the first 100 businesses pay a one-time $69 start fee
-- (paid in person) for their first 12 months of Standard, then the normal
-- monthly price. start_fee_cents is what the order costs instead of its
-- recurring periods.
ALTER TABLE plan_orders
    ADD COLUMN IF NOT EXISTS launch_offer BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN IF NOT EXISTS start_fee_cents INTEGER NOT NULL DEFAULT 0 CHECK (start_fee_cents >= 0);

-- A workspace claims the offer at most once (a cancelled order frees it).
CREATE UNIQUE INDEX IF NOT EXISTS idx_plan_orders_one_launch_offer
    ON plan_orders(workspace_id) WHERE launch_offer AND status <> 'cancelled';
