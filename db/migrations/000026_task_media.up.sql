-- Photos, videos and links that show how to do a task: taken on the
-- phone, picked from files, or linked (a video, a doc).
CREATE TABLE IF NOT EXISTS task_media (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    task_id BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    kind TEXT NOT NULL CHECK (kind IN ('photo', 'video', 'link')),
    title TEXT NOT NULL DEFAULT '' CHECK (char_length(title) <= 120),
    url TEXT NOT NULL DEFAULT '' CHECK (char_length(url) <= 2000),
    content_type TEXT NOT NULL DEFAULT '',
    -- Up to 50 MB (videos); photos are shrunk before they're stored.
    data BYTEA CHECK (data IS NULL OR octet_length(data) BETWEEN 1 AND 52428800),
    size INTEGER NOT NULL DEFAULT 0,
    created_by BIGINT REFERENCES users(id) ON DELETE SET NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CHECK ((kind = 'link' AND url <> '' AND data IS NULL) OR (kind <> 'link' AND data IS NOT NULL))
);
CREATE INDEX IF NOT EXISTS idx_task_media_task ON task_media (workspace_id, task_id, id);
