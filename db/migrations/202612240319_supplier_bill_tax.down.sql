-- The books would keep the tax on its own account with nothing to say which
-- bill it came from, so this refuses to run once a bill has recorded any.
DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM purchase_order_bills WHERE tax_cents IS NOT NULL OR tax_treatment <> 'unset') THEN
        RAISE EXCEPTION 'Supplier bills have recorded tax; dropping the columns would lose it';
    END IF;
END $$;
ALTER TABLE purchase_order_bills DROP CONSTRAINT IF EXISTS purchase_order_bills_tax;
ALTER TABLE purchase_order_bills DROP COLUMN IF EXISTS tax_treatment;
ALTER TABLE purchase_order_bills DROP COLUMN IF EXISTS tax_cents;
