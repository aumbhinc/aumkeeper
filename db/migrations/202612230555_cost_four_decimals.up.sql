-- #578: averaged cost kept to the cent let cost of goods and the inventory
-- account drift apart (10 at $3.00 + 5 at $4.00 averaged to $3.33; selling
-- all 15 left $0.05 in inventory). The moving-average product cost and the
-- cost recorded on a sale line are now kept to 4 decimals, as
-- stock_receipts.unit_cost already is. Only the cost of goods posted for a
-- line is rounded to cents, and it is stored on the line so the sale
-- journal, its reversals and the profit reports all use the same cents.
-- Prices, taxes and totals are unchanged (still cents).
--
-- Widening the scale rewrites these tables; they are small at this stage
-- (first businesses), and the old release reads and writes the wider
-- columns unchanged, so old and new machines can overlap during a deploy.
ALTER TABLE products ALTER COLUMN cost TYPE NUMERIC(14,4);
ALTER TABLE order_items ALTER COLUMN unit_cost_snapshot TYPE NUMERIC(16,4);
ALTER TABLE stock_receipts
    ALTER COLUMN cost_before TYPE NUMERIC(14,4),
    ALTER COLUMN cost_after TYPE NUMERIC(14,4);

-- The exact average behind products.cost (internal/repository/stock_value.go):
-- cost_basis_cents of stock over cost_basis_units, plus the odd cent that
-- rounded returns left. No average kept to a fixed number of decimals adds
-- up: 300 x $3.3333 is $999.99 when $1,000.00 was billed. The basis applies
-- only while it still rounds to cost, so a product from before this change,
-- a cost the owner types, and a delivery the previous release records during
-- the deploy all fall back to cost itself.
ALTER TABLE products
    ADD COLUMN cost_basis_cents BIGINT NOT NULL DEFAULT 0 CHECK (cost_basis_cents >= 0),
    ADD COLUMN cost_basis_units BIGINT NOT NULL DEFAULT 0 CHECK (cost_basis_units >= 0),
    ADD COLUMN cost_carry_cents BIGINT NOT NULL DEFAULT 0;
COMMENT ON COLUMN products.cost_basis_cents IS 'With cost_basis_units, the exact average cost: cents of stock over units, when it was last averaged (#578). Not the value on hand now.';

-- The cost of goods for the line, in cents, worked out when it sold under
-- the product's lock: the value of the stock on hand before the line less
-- the value after it. The lines of a product therefore add up to the value
-- of its stock, and the line that sells the last unit takes whatever value
-- is left, so the inventory account clears to $0.00 when stock does. NULL
-- for lines from before this change (and lines written by the previous
-- release during a deploy): readers then use the per-unit cents of the
-- snapshot times the units, which is what was posted for them.
ALTER TABLE order_items ADD COLUMN cogs_cents BIGINT CHECK (cogs_cents >= 0);
COMMENT ON COLUMN order_items.cogs_cents IS 'Cost of goods posted for this line, in cents (#578). NULL: unknown cost, or a line from before #578 whose posted cost is round(unit_cost_snapshot to cents) x quantity x pack_units.';
COMMENT ON COLUMN order_items.unit_cost_snapshot IS 'Moving-average cost per single stock unit when the line sold, to 4 decimals (#578); NULL means unknown.';
