DROP INDEX IF EXISTS idx_orders_client_token;
ALTER TABLE orders DROP CONSTRAINT IF EXISTS orders_pos_amounts_check;
ALTER TABLE orders
    DROP COLUMN IF EXISTS client_token,
    DROP COLUMN IF EXISTS tax,
    DROP COLUMN IF EXISTS tax_rate,
    DROP COLUMN IF EXISTS discount,
    DROP COLUMN IF EXISTS subtotal;
ALTER TABLE order_items DROP CONSTRAINT IF EXISTS order_items_discount_check;
ALTER TABLE order_items DROP COLUMN IF EXISTS discount;
DROP INDEX IF EXISTS idx_customers_walk_in;
ALTER TABLE customers DROP COLUMN IF EXISTS is_walk_in;
ALTER TABLE workspaces DROP CONSTRAINT IF EXISTS workspaces_sales_tax_rate_check;
ALTER TABLE workspaces DROP COLUMN IF EXISTS sales_tax_rate;
