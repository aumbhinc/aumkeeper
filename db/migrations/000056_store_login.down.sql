DROP TABLE IF EXISTS store_sessions;
DROP TABLE IF EXISTS store_devices;
DROP INDEX IF EXISTS idx_staff_workspace_pin;
ALTER TABLE staff DROP COLUMN IF EXISTS pin_set_at;
ALTER TABLE staff DROP COLUMN IF EXISTS pin_lookup;
