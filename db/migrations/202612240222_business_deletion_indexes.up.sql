-- #1511: deleting a business deletes its invoices, orders, products and stock
-- movements one by one, and each looks up the rows that point at it. Without
-- these indexes every lookup scanned every business's rows, so a business with
-- ordinary sales history could not be deleted in time.
-- The order_items indexes come first: a sale locks order_items and then
-- stock_movements, and building in the same order can't deadlock with it.
CREATE INDEX IF NOT EXISTS idx_order_items_product
    ON order_items(product_id);
CREATE INDEX IF NOT EXISTS idx_order_items_pack
    ON order_items(pack_id) WHERE pack_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_stock_movements_order
    ON stock_movements(order_id) WHERE order_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_stock_count_lines_movement
    ON stock_count_lines(movement_id) WHERE movement_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_stock_count_lines_product
    ON stock_count_lines(product_id);
CREATE INDEX IF NOT EXISTS idx_stock_receipts_movement
    ON stock_receipts(movement_id) WHERE movement_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_invoice_emails_invoice
    ON invoice_emails(invoice_id);
CREATE INDEX IF NOT EXISTS idx_assistant_drafts_order
    ON assistant_drafts(order_id) WHERE order_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_support_cases_order
    ON support_cases(order_id) WHERE order_id IS NOT NULL;
