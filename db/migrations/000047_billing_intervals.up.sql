-- Preserve the quoted monthly terms of existing subscriptions and orders.
-- New purchases write their own amount and interval.
ALTER TABLE subscriptions
    ADD COLUMN IF NOT EXISTS billing_interval TEXT NOT NULL DEFAULT 'month' CHECK (billing_interval IN ('month', 'week')),
    ADD COLUMN IF NOT EXISTS unit_price_cents INTEGER NOT NULL DEFAULT 0 CHECK (unit_price_cents >= 0);

UPDATE subscriptions
SET unit_price_cents = CASE plan WHEN 'specialist' THEN 200000 WHEN 'standard' THEN 6900 END
WHERE unit_price_cents = 0 AND plan IN ('specialist', 'standard');

ALTER TABLE plan_orders
    ADD COLUMN IF NOT EXISTS billing_interval TEXT NOT NULL DEFAULT 'month' CHECK (billing_interval IN ('month', 'week')),
    ADD COLUMN IF NOT EXISTS unit_price_cents INTEGER NOT NULL DEFAULT 0 CHECK (unit_price_cents >= 0),
    ADD COLUMN IF NOT EXISTS weeks_paid INTEGER CHECK (weeks_paid BETWEEN 1 AND 24);

UPDATE plan_orders
SET unit_price_cents = CASE plan WHEN 'specialist' THEN 200000 ELSE 6900 END
WHERE unit_price_cents = 0;
