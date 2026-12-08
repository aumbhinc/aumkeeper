-- Staff performance: task reviews rated by category, manager feedback,
-- improvement plans with training tasks and materials, and staff photos.

-- Improvement plans are opened by a manager after a low rating. Training
-- tasks link to them through tasks.plan_id.
CREATE TABLE IF NOT EXISTS improvement_plans (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    staff_id BIGINT NOT NULL REFERENCES staff(id) ON DELETE CASCADE,
    notes TEXT NOT NULL CHECK (notes <> ''),
    status TEXT NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'closed')),
    outcome TEXT NOT NULL DEFAULT '',
    -- The staff member's average rating over the 90 days before the plan
    -- opened (NULL when they had no reviews), to measure improvement.
    baseline_rating NUMERIC(3,2) CHECK (baseline_rating BETWEEN 1 AND 5),
    baseline_reviews INTEGER NOT NULL DEFAULT 0,
    created_by BIGINT REFERENCES users(id) ON DELETE SET NULL,
    created_by_name TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    closed_at TIMESTAMPTZ
);
CREATE INDEX IF NOT EXISTS idx_improvement_plans_staff ON improvement_plans(staff_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_improvement_plans_open
    ON improvement_plans(workspace_id) WHERE status = 'open';

-- Tasks can be cancelled (so nobody is penalised for them) and can be
-- training assigned under an improvement plan.
ALTER TABLE tasks DROP CONSTRAINT IF EXISTS tasks_status_check;
ALTER TABLE tasks ADD CONSTRAINT tasks_status_check
    CHECK (status IN ('todo', 'in_progress', 'done', 'cancelled'));
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS cancelled_at TIMESTAMPTZ;
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS cancel_reason TEXT NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS kind TEXT NOT NULL DEFAULT 'work';
ALTER TABLE tasks DROP CONSTRAINT IF EXISTS tasks_kind_check;
ALTER TABLE tasks ADD CONSTRAINT tasks_kind_check CHECK (kind IN ('work', 'training'));
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS plan_id BIGINT
    REFERENCES improvement_plans(id) ON DELETE SET NULL;
CREATE INDEX IF NOT EXISTS idx_tasks_plan ON tasks(plan_id) WHERE plan_id IS NOT NULL;

-- One evaluation per finished task. Names, position and task details are
-- copied in when the review is saved, so history stays as it was even if
-- the staff profile or task is edited or deleted later.
CREATE TABLE IF NOT EXISTS task_reviews (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    task_id BIGINT UNIQUE REFERENCES tasks(id) ON DELETE SET NULL,
    staff_id BIGINT REFERENCES staff(id) ON DELETE SET NULL,

    staff_name TEXT NOT NULL,
    job_role TEXT NOT NULL DEFAULT '',
    task_title TEXT NOT NULL,
    task_kind TEXT NOT NULL DEFAULT 'work',
    due_date DATE,
    completed_at TIMESTAMPTZ,
    -- NULL when the task had no due date.
    on_time BOOLEAN,

    completion SMALLINT NOT NULL CHECK (completion BETWEEN 1 AND 5),
    quality SMALLINT NOT NULL CHECK (quality BETWEEN 1 AND 5),
    timeliness SMALLINT NOT NULL CHECK (timeliness BETWEEN 1 AND 5),
    consistency SMALLINT NOT NULL CHECK (consistency BETWEEN 1 AND 5),
    -- NULL when training did not apply to this task.
    training SMALLINT CHECK (training BETWEEN 1 AND 5),
    -- Average of the categories rated.
    overall NUMERIC(3,2) NOT NULL CHECK (overall BETWEEN 1 AND 5),
    comment TEXT NOT NULL DEFAULT '',

    reviewer_id BIGINT REFERENCES users(id) ON DELETE SET NULL,
    reviewer_name TEXT NOT NULL DEFAULT '',
    reviewed_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_task_reviews_workspace ON task_reviews(workspace_id, reviewed_at);
CREATE INDEX IF NOT EXISTS idx_task_reviews_staff ON task_reviews(staff_id, reviewed_at);

-- Comments and feedback from managers.
CREATE TABLE IF NOT EXISTS staff_feedback (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    staff_id BIGINT NOT NULL REFERENCES staff(id) ON DELETE CASCADE,
    author_id BIGINT REFERENCES users(id) ON DELETE SET NULL,
    author_name TEXT NOT NULL DEFAULT '',
    body TEXT NOT NULL CHECK (body <> ''),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_staff_feedback_staff ON staff_feedback(staff_id, created_at DESC);

-- Training videos, photos and links attached to an improvement plan.
-- Links are stored as URLs; photos are stored as a resized JPEG.
CREATE TABLE IF NOT EXISTS plan_resources (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    plan_id BIGINT NOT NULL REFERENCES improvement_plans(id) ON DELETE CASCADE,
    kind TEXT NOT NULL CHECK (kind IN ('video', 'photo', 'link')),
    title TEXT NOT NULL CHECK (title <> ''),
    url TEXT NOT NULL DEFAULT '',
    image BYTEA CHECK (image IS NULL OR octet_length(image) BETWEEN 1 AND 2097152),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CHECK (url <> '' OR image IS NOT NULL)
);
CREATE INDEX IF NOT EXISTS idx_plan_resources_plan ON plan_resources(plan_id, created_at);

-- One profile photo per staff member, stored as a small JPEG.
CREATE TABLE IF NOT EXISTS staff_photos (
    staff_id BIGINT PRIMARY KEY REFERENCES staff(id) ON DELETE CASCADE,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    data BYTEA NOT NULL CHECK (octet_length(data) BETWEEN 1 AND 524288),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
