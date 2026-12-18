-- Stock movements, receipts, product costs and posted accounting journals
-- stay; only the supplier and purchase-order detail goes.
DROP TABLE IF EXISTS purchase_order_bills;
DROP INDEX IF EXISTS stock_receipts_po_line;
ALTER TABLE stock_receipts DROP CONSTRAINT IF EXISTS stock_receipts_po_line_fk;
ALTER TABLE stock_receipts DROP COLUMN IF EXISTS po_line_id;
DROP TABLE IF EXISTS purchase_order_lines;
DROP TABLE IF EXISTS purchase_orders;
DROP TABLE IF EXISTS suppliers;
