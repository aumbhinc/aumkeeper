DROP TABLE IF EXISTS staff_photos;
DROP TABLE IF EXISTS plan_resources;
DROP TABLE IF EXISTS staff_feedback;
DROP TABLE IF EXISTS task_reviews;

DROP INDEX IF EXISTS idx_tasks_plan;
ALTER TABLE tasks DROP COLUMN IF EXISTS plan_id;
ALTER TABLE tasks DROP CONSTRAINT IF EXISTS tasks_kind_check;
ALTER TABLE tasks DROP COLUMN IF EXISTS kind;
ALTER TABLE tasks DROP COLUMN IF EXISTS cancel_reason;
ALTER TABLE tasks DROP COLUMN IF EXISTS cancelled_at;
-- Cancelled tasks have no place in the old schema: reopen them.
UPDATE tasks SET status = 'todo' WHERE status = 'cancelled';
ALTER TABLE tasks DROP CONSTRAINT IF EXISTS tasks_status_check;
ALTER TABLE tasks ADD CONSTRAINT tasks_status_check
    CHECK (status IN ('todo', 'in_progress', 'done'));

DROP TABLE IF EXISTS improvement_plans;
