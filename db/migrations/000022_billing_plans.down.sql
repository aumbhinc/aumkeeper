DROP TABLE IF EXISTS plan_orders;
ALTER TABLE subscriptions DROP COLUMN IF EXISTS paid_through;
ALTER TABLE subscriptions DROP CONSTRAINT IF EXISTS subscriptions_payment_method_check;
ALTER TABLE subscriptions DROP COLUMN IF EXISTS payment_method;
ALTER TABLE subscriptions DROP CONSTRAINT IF EXISTS subscriptions_locations_check;
ALTER TABLE subscriptions DROP COLUMN IF EXISTS locations;
