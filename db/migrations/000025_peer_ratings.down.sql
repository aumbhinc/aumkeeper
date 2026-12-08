-- Teammate ratings have no task, and extra raters per task would break
-- the one-rating-per-task rule: keep only the latest rating of each task.
DELETE FROM task_reviews WHERE kind = 'teammate';
DELETE FROM task_reviews a USING task_reviews b
WHERE a.task_id = b.task_id AND (a.updated_at, a.id) < (b.updated_at, b.id);
DROP INDEX IF EXISTS task_reviews_teammate_daily;
ALTER TABLE task_reviews DROP CONSTRAINT IF EXISTS task_reviews_teammate_day_check;
ALTER TABLE task_reviews DROP COLUMN IF EXISTS rated_on;
ALTER TABLE task_reviews DROP COLUMN IF EXISTS by_manager;
ALTER TABLE task_reviews DROP CONSTRAINT IF EXISTS task_reviews_kind_check;
ALTER TABLE task_reviews DROP COLUMN IF EXISTS kind;
DROP INDEX IF EXISTS idx_task_reviews_task;
DROP INDEX IF EXISTS task_reviews_task_reviewer;
ALTER TABLE task_reviews ADD CONSTRAINT task_reviews_task_id_key UNIQUE (task_id);
