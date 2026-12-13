DROP INDEX IF EXISTS idx_tasks_pickup_order;
ALTER TABLE tasks DROP COLUMN IF EXISTS pickup_order_id;
