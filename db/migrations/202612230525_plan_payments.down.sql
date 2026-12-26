DROP TRIGGER IF EXISTS preserve_plan_payment ON plan_payments;
DROP FUNCTION IF EXISTS preserve_plan_payment();
DROP TABLE IF EXISTS plan_payments;

ALTER TABLE plan_orders
    DROP COLUMN IF EXISTS periods_due,
    DROP COLUMN IF EXISTS paid_through_before,
    DROP COLUMN IF EXISTS paid_through_after,
    DROP COLUMN IF EXISTS status_before,
    DROP COLUMN IF EXISTS plan_before,
    DROP COLUMN IF EXISTS locations_before,
    DROP COLUMN IF EXISTS billing_interval_before,
    DROP COLUMN IF EXISTS unit_price_cents_before,
    DROP COLUMN IF EXISTS payment_method_before;

-- A refunded order was paid back: the older schema only knows cancelled.
UPDATE plan_orders SET status = 'cancelled' WHERE status = 'refunded';
ALTER TABLE plan_orders DROP CONSTRAINT IF EXISTS plan_orders_status_check;
ALTER TABLE plan_orders ADD CONSTRAINT plan_orders_status_check
    CHECK (status IN ('pending', 'activated', 'cancelled'));
