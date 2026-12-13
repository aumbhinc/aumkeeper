ALTER TABLE tasks ADD COLUMN pickup_order_id BIGINT REFERENCES orders(id) ON DELETE CASCADE;

CREATE UNIQUE INDEX idx_tasks_pickup_order ON tasks(pickup_order_id) WHERE pickup_order_id IS NOT NULL;
