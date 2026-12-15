-- A session stays with the business it first opened (#547). Without this,
-- a session resolves to the user's first membership on every request, so
-- removing someone from that business silently moves their live session,
-- and any tab still open, into their next business, where a stale form
-- can save. Pinned sessions end instead when that membership goes; the
-- person signs in again. NULL means not pinned yet (signed in before a
-- business existed, or before this migration); it is pinned on first use.
ALTER TABLE sessions ADD COLUMN workspace_id bigint REFERENCES workspaces(id) ON DELETE CASCADE;
-- Pin live sessions to the business they resolve to today, so none of them
-- can drift either.
UPDATE sessions s SET workspace_id = (
    SELECT m.workspace_id FROM workspace_members m
    WHERE m.user_id = s.user_id
    ORDER BY m.created_at, m.workspace_id
    LIMIT 1
) WHERE s.workspace_id IS NULL;
CREATE INDEX idx_sessions_workspace ON sessions(workspace_id);
