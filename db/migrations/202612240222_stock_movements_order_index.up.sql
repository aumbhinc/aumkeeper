-- #1511: deleting an order sets stock_movements.order_id to NULL. Without an
-- index that scanned every business's movements once per deleted order, so a
-- business with ordinary sales history could not be deleted in time.
CREATE INDEX IF NOT EXISTS idx_stock_movements_order
    ON stock_movements(order_id) WHERE order_id IS NOT NULL;
