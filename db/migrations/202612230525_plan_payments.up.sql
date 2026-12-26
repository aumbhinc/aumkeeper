-- Manual subscription payments (#938). Every amount AumKeeper staff
-- receive for a plan order, or give back, is one append-only row. An order
-- activates once its payments cover the amount due; a full refund of the
-- latest activated order puts back the subscription that order replaced.

ALTER TABLE plan_orders DROP CONSTRAINT IF EXISTS plan_orders_status_check;
ALTER TABLE plan_orders ADD CONSTRAINT plan_orders_status_check
    CHECK (status IN ('pending', 'activated', 'cancelled', 'refunded'));

-- periods_due: billing periods the payments are for, fixed by the first
-- payment. paid_through_before/after: the in-person paid-through day just
-- before and after activation, so a full refund can restore it exactly.
ALTER TABLE plan_orders
    ADD COLUMN IF NOT EXISTS periods_due INTEGER CHECK (periods_due BETWEEN 1 AND 24),
    ADD COLUMN IF NOT EXISTS paid_through_before DATE,
    ADD COLUMN IF NOT EXISTS paid_through_after DATE;

-- The rest of the subscription just before activation, which a full refund
-- also restores. trial_ends_at is not kept: activation never changes it.
-- Orders activated before these columns existed have no paid_through_after,
-- and what they replaced is not known. When paid_through_after is set and
-- status_before is not, the business had no subscription row before.
ALTER TABLE plan_orders
    ADD COLUMN IF NOT EXISTS status_before TEXT,
    ADD COLUMN IF NOT EXISTS plan_before TEXT,
    ADD COLUMN IF NOT EXISTS locations_before INTEGER,
    ADD COLUMN IF NOT EXISTS billing_interval_before TEXT,
    ADD COLUMN IF NOT EXISTS unit_price_cents_before INTEGER,
    ADD COLUMN IF NOT EXISTS payment_method_before TEXT;

CREATE TABLE IF NOT EXISTS plan_payments (
    id BIGSERIAL PRIMARY KEY,
    order_id BIGINT NOT NULL REFERENCES plan_orders(id) ON DELETE CASCADE,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    kind TEXT NOT NULL CHECK (kind IN ('payment', 'refund')),
    amount_cents INTEGER NOT NULL CHECK (amount_cents > 0),
    method TEXT NOT NULL CHECK (method IN ('cash', 'check', 'card', 'bank_transfer', 'other')),
    reference TEXT NOT NULL DEFAULT '' CHECK (length(reference) <= 200),
    -- One row per submitted form: a resubmitted form records nothing new.
    idempotency_key TEXT NOT NULL UNIQUE CHECK (idempotency_key <> '' AND length(idempotency_key) <= 100),
    recorded_by_email TEXT NOT NULL,
    recorded_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_plan_payments_order ON plan_payments(order_id, id);

-- Orders activated before this ledger: one payment for what was collected.
INSERT INTO plan_payments (order_id, workspace_id, kind, amount_cents, method, idempotency_key, recorded_by_email, recorded_at)
SELECT id, workspace_id, 'payment',
       CASE WHEN launch_offer THEN start_fee_cents
            ELSE unit_price_cents * GREATEST(locations, 1) * COALESCE(weeks_paid, months_paid, 1) END,
       'other', 'backfill:' || id, activated_by_email, COALESCE(activated_at, created_at)
FROM plan_orders
WHERE status = 'activated'
  AND CASE WHEN launch_offer THEN start_fee_cents ELSE unit_price_cents END > 0
ON CONFLICT (idempotency_key) DO NOTHING;

UPDATE plan_orders SET periods_due = COALESCE(weeks_paid, months_paid)
WHERE status = 'activated' AND periods_due IS NULL AND COALESCE(weeks_paid, months_paid) BETWEEN 1 AND 24;

-- Money records are never edited or removed, except when the business
-- itself is deleted through the authorized workspace deletion.
CREATE OR REPLACE FUNCTION preserve_plan_payment() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' AND current_setting('aumkeeper.delete_workspace', true) = OLD.workspace_id::text THEN
        RETURN OLD;
    END IF;
    RAISE EXCEPTION 'Plan payments are append-only';
END $$;

DROP TRIGGER IF EXISTS preserve_plan_payment ON plan_payments;
CREATE TRIGGER preserve_plan_payment BEFORE UPDATE OR DELETE ON plan_payments
    FOR EACH ROW EXECUTE FUNCTION preserve_plan_payment();
