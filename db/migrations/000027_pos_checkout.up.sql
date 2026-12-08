-- Point of sale: sales tax, discounts, walk-in sales, and protection
-- against placing the same sale twice.

-- One sales tax rate per workspace, in percent (8.25 = 8.25%). 0 = none.
ALTER TABLE workspaces ADD COLUMN IF NOT EXISTS sales_tax_rate NUMERIC(6,3) NOT NULL DEFAULT 0;
ALTER TABLE workspaces DROP CONSTRAINT IF EXISTS workspaces_sales_tax_rate_check;
ALTER TABLE workspaces ADD CONSTRAINT workspaces_sales_tax_rate_check
    CHECK (sales_tax_rate >= 0 AND sales_tax_rate <= 30);

-- Each workspace gets at most one "Walk-in customer", created by the first
-- walk-in sale, so quick sales don't need a customer record of their own.
ALTER TABLE customers ADD COLUMN IF NOT EXISTS is_walk_in BOOLEAN NOT NULL DEFAULT FALSE;
CREATE UNIQUE INDEX IF NOT EXISTS idx_customers_walk_in ON customers(workspace_id) WHERE is_walk_in;

-- A line's discount in dollars; line_total is what the line costs after it.
ALTER TABLE order_items ADD COLUMN IF NOT EXISTS discount NUMERIC(12,2) NOT NULL DEFAULT 0;
ALTER TABLE order_items DROP CONSTRAINT IF EXISTS order_items_discount_check;
ALTER TABLE order_items ADD CONSTRAINT order_items_discount_check CHECK (discount >= 0);

-- total = subtotal − discount + tax, where subtotal is the sum of the
-- lines' totals, discount is money off the whole order, and tax was worked
-- out at tax_rate. client_token is a one-time key from the new order page:
-- the same sale submitted twice is only placed once.
ALTER TABLE orders
    ADD COLUMN IF NOT EXISTS subtotal NUMERIC(14,2) NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS discount NUMERIC(14,2) NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS tax_rate NUMERIC(6,3) NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS tax NUMERIC(12,2) NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS client_token TEXT NOT NULL DEFAULT '';
ALTER TABLE orders DROP CONSTRAINT IF EXISTS orders_pos_amounts_check;
ALTER TABLE orders ADD CONSTRAINT orders_pos_amounts_check
    CHECK (subtotal >= 0 AND discount >= 0 AND tax >= 0 AND tax_rate >= 0 AND char_length(client_token) <= 64);
CREATE UNIQUE INDEX IF NOT EXISTS idx_orders_client_token
    ON orders(workspace_id, client_token) WHERE client_token <> '';

-- Orders placed before this had no discounts or tax.
UPDATE orders SET subtotal = total WHERE subtotal = 0 AND discount = 0 AND tax = 0 AND total <> 0;
