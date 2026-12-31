ALTER TABLE tasks DROP CONSTRAINT tasks_kind_check;
ALTER TABLE tasks ADD CONSTRAINT tasks_kind_check CHECK (kind IN ('work', 'training', 'maintenance'));

-- Only linked repairs, never infer the kind from a free-text title.
UPDATE tasks t SET kind = 'maintenance'
FROM routine_rounds r
WHERE r.workspace_id = t.workspace_id AND r.task_id = t.id AND t.kind = 'work';
