-- Tell the person who gave Aum a job when it finishes, fails or waits for
-- their approval (#954). One row per event of an objective, written in the
-- same transaction as the change itself, so a transition produces exactly
-- one notice: the unique key makes a repeat a no-op. seen_at drives the
-- badge in the sessions sidebar; emailed_at is claimed before the email is
-- sent, so a notification is never sent twice.
CREATE TABLE aum_session_notices (
    id bigserial PRIMARY KEY,
    workspace_id bigint NOT NULL,
    objective_id bigint NOT NULL,
    -- The person who requested the objective.
    user_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    kind text NOT NULL CHECK (kind IN ('needs_approval', 'succeeded', 'failed')),
    -- The approval step for needs_approval; empty for the others.
    ref text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT NOW(),
    seen_at timestamptz,
    emailed_at timestamptz,
    UNIQUE (objective_id, kind, ref),
    FOREIGN KEY (workspace_id, objective_id) REFERENCES aum_objectives(workspace_id, id) ON DELETE CASCADE
);
CREATE INDEX idx_aum_session_notices_unseen ON aum_session_notices(workspace_id, user_id) WHERE seen_at IS NULL;
CREATE INDEX idx_aum_session_notices_unsent ON aum_session_notices(id) WHERE emailed_at IS NULL;
