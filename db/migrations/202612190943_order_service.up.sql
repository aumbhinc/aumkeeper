-- How a counter order is served: dine-in or takeaway. Empty means not stated
-- (retail sales and every order placed before this column existed).
ALTER TABLE orders ADD COLUMN IF NOT EXISTS service TEXT NOT NULL DEFAULT '';
ALTER TABLE orders DROP CONSTRAINT IF EXISTS orders_service_check;
ALTER TABLE orders ADD CONSTRAINT orders_service_check CHECK (service IN ('', 'dine_in', 'takeaway'));
