-- Totals stay right without this: the amount is part of orders.discount, and
-- receipts then show it as an ordinary discount.
ALTER TABLE orders DROP CONSTRAINT IF EXISTS orders_tax_removed_in_discount;
ALTER TABLE orders DROP COLUMN IF EXISTS tax_removed;
