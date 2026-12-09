ALTER TABLE plan_orders
    DROP COLUMN IF EXISTS weeks_paid,
    DROP COLUMN IF EXISTS unit_price_cents,
    DROP COLUMN IF EXISTS billing_interval;

ALTER TABLE subscriptions
    DROP COLUMN IF EXISTS unit_price_cents,
    DROP COLUMN IF EXISTS billing_interval;
