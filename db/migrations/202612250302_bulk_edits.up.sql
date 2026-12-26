-- Bulk edits (#1708): one change to many existing records. A change is saved
-- as 'prepared' first, with every record's value before and after, so the
-- owner checks exactly what will be applied. Applying and undoing each write
-- only where the record still has the value on file here.
--
-- Names are not copied: a deleted customer's name must not live on here.
CREATE TABLE bulk_edits (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    kind TEXT NOT NULL CHECK (char_length(kind) BETWEEN 1 AND 40),
    field TEXT NOT NULL CHECK (char_length(field) BETWEEN 1 AND 40),
    action TEXT NOT NULL CHECK (action IN ('set', 'clear', 'replace')),
    find_text TEXT NOT NULL DEFAULT '' CHECK (char_length(find_text) <= 200),
    new_value TEXT NOT NULL DEFAULT '' CHECK (char_length(new_value) <= 200),
    status TEXT NOT NULL DEFAULT 'prepared' CHECK (status IN ('prepared', 'applied', 'undone')),
    selected INTEGER NOT NULL CHECK (selected >= 0),
    too_long INTEGER NOT NULL DEFAULT 0 CHECK (too_long >= 0),
    user_id BIGINT REFERENCES users(id) ON DELETE SET NULL,
    user_email TEXT NOT NULL DEFAULT '',
    undone_by_email TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    applied_at TIMESTAMPTZ,
    undone_at TIMESTAMPTZ,
    UNIQUE (workspace_id, id)
);
CREATE INDEX bulk_edits_recent ON bulk_edits(workspace_id, kind, id DESC);

CREATE TABLE bulk_edit_changes (
    bulk_edit_id BIGINT NOT NULL,
    workspace_id BIGINT NOT NULL,
    record_id BIGINT NOT NULL,
    before_value TEXT NOT NULL,
    after_value TEXT NOT NULL,
    -- left: not applied, because the record had changed or was gone.
    -- undo_left: applied, then not undone for the same reason.
    state TEXT NOT NULL DEFAULT 'prepared' CHECK (state IN ('prepared', 'applied', 'left', 'undone', 'undo_left')),
    PRIMARY KEY (bulk_edit_id, record_id),
    FOREIGN KEY (workspace_id, bulk_edit_id) REFERENCES bulk_edits(workspace_id, id) ON DELETE CASCADE
);
