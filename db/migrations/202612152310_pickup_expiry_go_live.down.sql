DROP INDEX IF EXISTS orders_pickup_unaccepted_scan;
ALTER TABLE pickup_workflows DROP COLUMN IF EXISTS expired_by_system_at;
DROP TABLE IF EXISTS pickup_expiry_go_live;
DROP FUNCTION IF EXISTS keep_pickup_expiry_go_live();
