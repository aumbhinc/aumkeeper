-- The dashboard reads sales by date and unpaid invoices on every visit;
-- these keep those reads fast as a workspace's history grows.
CREATE INDEX IF NOT EXISTS idx_orders_workspace_date ON orders(workspace_id, order_date);
CREATE INDEX IF NOT EXISTS idx_invoices_workspace_unpaid
    ON invoices(workspace_id, due_date) WHERE status = 'unpaid';
