-- Prices that already include tax (#1339). The business chooses it; each
-- order keeps how it was priced, so changing the setting never touches a
-- sale already made.
ALTER TABLE workspaces ADD COLUMN prices_include_tax BOOLEAN NOT NULL DEFAULT FALSE;

-- total = subtotal - discount + tax while tax_inclusive is false, which is
-- every order so far and every order the previous release writes.
-- total = subtotal - discount, with tax inside it, when it is true.
-- Net sales are total - tax either way.
ALTER TABLE orders ADD COLUMN tax_inclusive BOOLEAN NOT NULL DEFAULT FALSE;
-- Checked against existing orders now: the restore drill (#46) refuses a
-- database with unchecked constraints.
ALTER TABLE orders ADD CONSTRAINT orders_tax_inside_total
    CHECK (NOT tax_inclusive OR (total = subtotal - discount AND tax <= total));

-- What the tax was called when the order was placed, and the seller's tax
-- number when the invoice was issued ('' for none). NULL means not recorded:
-- written by an earlier release. Those rows show the business's current name
-- and number until the owner next changes them, when the old ones are
-- written here (SaveTaxSettings).
ALTER TABLE orders ADD COLUMN tax_name TEXT;
ALTER TABLE invoices ADD COLUMN seller_tax_number TEXT;
