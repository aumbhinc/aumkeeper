DROP INDEX IF EXISTS idx_plan_orders_one_launch_offer;
ALTER TABLE plan_orders
    DROP COLUMN IF EXISTS start_fee_cents,
    DROP COLUMN IF EXISTS launch_offer;
