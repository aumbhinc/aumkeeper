-- A record of each time a manager publishes a week of the schedule (#429):
-- who, when, how many shifts went out, and which coverage warnings they
-- acknowledged instead of fixing.
CREATE TABLE IF NOT EXISTS schedule_publications (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    week_start DATE NOT NULL,
    published_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    actor_user_id BIGINT REFERENCES users(id) ON DELETE SET NULL,
    actor_email TEXT NOT NULL,
    shift_count INTEGER NOT NULL CHECK (shift_count >= 0),
    acknowledged TEXT[] NOT NULL DEFAULT '{}'
);
CREATE INDEX IF NOT EXISTS idx_schedule_publications_week
    ON schedule_publications(workspace_id, week_start, id DESC);
