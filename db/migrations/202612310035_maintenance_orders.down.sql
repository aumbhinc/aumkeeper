UPDATE tasks SET kind = 'work' WHERE kind = 'maintenance';
ALTER TABLE tasks DROP CONSTRAINT tasks_kind_check;
ALTER TABLE tasks ADD CONSTRAINT tasks_kind_check CHECK (kind IN ('work', 'training'));
