-- Order and buy by the case, step 1 of 2 (#1743).
--
-- An order line keeps counting in the unit it was ordered in and gains a
-- multiplier. On a line with pack_units = 1, which is every line there is
-- today, nothing changes. On a case line ordered_units, received_units and
-- cancelled_units count cases and unit_cost_cents is the cost of one case, so
-- a count times unit_cost_cents stays exact money; what a line means for
-- stock is its counts times pack_units.
--
-- Additive only: the release before this one never reads the column, and no
-- form makes a case line yet, because that release would take its cases for
-- single units.
ALTER TABLE purchase_order_lines
    ADD COLUMN pack_units INTEGER NOT NULL DEFAULT 1,
    ADD CONSTRAINT purchase_order_lines_pack_units CHECK (pack_units BETWEEN 1 AND 100000),
    -- A line's stock units stay within one delivery's limit, as they do for
    -- single units, so multiplying any of its counts fits an integer.
    ADD CONSTRAINT purchase_order_lines_stock_units CHECK (ordered_units::bigint * pack_units <= 10000000);
COMMENT ON COLUMN purchase_order_lines.pack_units IS 'Stock units in one of what the line counts: 1 for single units, 12 for a case of 12. ordered_units, received_units and cancelled_units count cases on a case line and unit_cost_cents is the cost of one case; multiply the counts, never the cost, by pack_units for stock units.';
