-- The tax on a supplier's bill and how it was treated (#1538, #1534).
-- tax_cents is the tax as typed from the bill, part of cents; NULL when none
-- was entered. tax_treatment is the owner's setting when the bill was
-- recorded, kept so that changing the setting changes no old bill:
-- 'recoverable' posted the tax to its own account, 'in_cost' left it in the
-- cost, and 'unset' is every bill so far and every bill the previous release
-- writes, whose tax, if any, is not known.
ALTER TABLE purchase_order_bills
    ADD COLUMN tax_cents BIGINT,
    ADD COLUMN tax_treatment TEXT NOT NULL DEFAULT 'unset';
ALTER TABLE purchase_order_bills ADD CONSTRAINT purchase_order_bills_tax CHECK (
    tax_treatment IN ('unset', 'recoverable', 'in_cost')
    AND (tax_cents IS NULL OR (tax_cents BETWEEN 0 AND cents AND tax_treatment <> 'unset')));
