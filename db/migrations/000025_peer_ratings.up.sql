-- Any team member can rate a teammate: once per finished task (each
-- person their own rating), or "anytime" for a teammate's overall work
-- (one a day per teammate; rating again that day replaces it).

-- One rating per person per task, instead of one per task.
ALTER TABLE task_reviews DROP CONSTRAINT IF EXISTS task_reviews_task_id_key;
CREATE UNIQUE INDEX IF NOT EXISTS task_reviews_task_reviewer
    ON task_reviews (task_id, reviewer_id) WHERE task_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_task_reviews_task ON task_reviews (task_id);

-- kind: 'task' rates a finished task; 'teammate' rates a person's work in
-- general and has no task.
ALTER TABLE task_reviews ADD COLUMN IF NOT EXISTS kind TEXT NOT NULL DEFAULT 'task';
ALTER TABLE task_reviews DROP CONSTRAINT IF EXISTS task_reviews_kind_check;
ALTER TABLE task_reviews ADD CONSTRAINT task_reviews_kind_check CHECK (kind IN ('task', 'teammate'));

-- by_manager: the rater was an owner or admin when they rated. Ratings
-- made before this change were all by managers.
ALTER TABLE task_reviews ADD COLUMN IF NOT EXISTS by_manager BOOLEAN NOT NULL DEFAULT TRUE;

-- rated_on: the business day of a teammate rating.
ALTER TABLE task_reviews ADD COLUMN IF NOT EXISTS rated_on DATE;
ALTER TABLE task_reviews DROP CONSTRAINT IF EXISTS task_reviews_teammate_day_check;
ALTER TABLE task_reviews ADD CONSTRAINT task_reviews_teammate_day_check
    CHECK (kind <> 'teammate' OR (rated_on IS NOT NULL AND task_id IS NULL));
CREATE UNIQUE INDEX IF NOT EXISTS task_reviews_teammate_daily
    ON task_reviews (reviewer_id, staff_id, rated_on) WHERE kind = 'teammate';
