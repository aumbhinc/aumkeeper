-- An older release would add tax on top of prices that include it, and could
-- not explain the totals of sales priced that way, so this refuses to run
-- once either exists.
DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM workspaces WHERE prices_include_tax) OR EXISTS (SELECT 1 FROM orders WHERE tax_inclusive) THEN
        RAISE EXCEPTION 'A business has prices that include tax; dropping the columns would misread its sales';
    END IF;
END $$;
ALTER TABLE invoices DROP COLUMN IF EXISTS seller_tax_number;
ALTER TABLE orders DROP COLUMN IF EXISTS tax_name;
ALTER TABLE orders DROP CONSTRAINT IF EXISTS orders_tax_inside_total;
ALTER TABLE orders DROP COLUMN IF EXISTS tax_inclusive;
ALTER TABLE workspaces DROP COLUMN IF EXISTS prices_include_tax;
