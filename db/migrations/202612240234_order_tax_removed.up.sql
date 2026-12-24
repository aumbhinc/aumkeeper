-- The tax taken off a sale made with no tax, when its prices included it and
-- the owner chose to reduce them (#1535). It is part of orders.discount, so
-- total = subtotal - discount still holds and refunds, reports and the books
-- need nothing new; this says how much of that discount was the tax. 0 on
-- every order so far and every order the previous release writes.
ALTER TABLE orders ADD COLUMN tax_removed NUMERIC(14,2) NOT NULL DEFAULT 0;
-- NOT VALID: no existing row can break it, so skip the table scan.
ALTER TABLE orders ADD CONSTRAINT orders_tax_removed_in_discount
    CHECK (tax_removed = 0 OR (tax_removed > 0 AND tax_removed <= discount AND tax_inclusive AND tax = 0)) NOT VALID;
