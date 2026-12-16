DROP TRIGGER IF EXISTS orders_no_unclaimed ON orders;
DROP TRIGGER IF EXISTS products_no_unclaimed_publish ON products;
DROP TRIGGER IF EXISTS storefronts_no_unclaimed_public ON storefronts;
DROP FUNCTION IF EXISTS forbid_unclaimed_public();
DROP FUNCTION IF EXISTS is_unclaimed_workspace(BIGINT);
DROP TABLE IF EXISTS prospect_audit;
DROP TABLE IF EXISTS prospect_menu_items;
DROP INDEX IF EXISTS idx_workspaces_unclaimed;
ALTER TABLE workspaces DROP COLUMN IF EXISTS unclaimed;
