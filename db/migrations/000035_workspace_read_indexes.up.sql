-- Match the catalog's case-insensitive ordering and dashboard recent-order query.
CREATE INDEX IF NOT EXISTS idx_products_ws_lower_name_id ON products(workspace_id, lower(name), id);
CREATE INDEX IF NOT EXISTS idx_orders_ws_created_id ON orders(workspace_id, created_at DESC, id DESC);
