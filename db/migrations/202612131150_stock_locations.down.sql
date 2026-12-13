-- Export location balances before rollback. Product totals remain unchanged.
DROP TRIGGER reconcile_stock_locations ON products;
DROP FUNCTION reconcile_location_stock();
DROP TABLE location_stock;
DROP TABLE stock_locations;
DROP INDEX products_location_key;
