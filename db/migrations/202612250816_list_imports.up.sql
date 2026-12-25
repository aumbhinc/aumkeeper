-- Undo a list (#1716): which records each pasted list or file added.
-- stamp is the record's xmin when it was added: Postgres changes it on every
-- update, so a record with another stamp was touched since and is left alone.
-- No names or other details are copied: a deleted customer must not live on.
CREATE TABLE list_imports (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    kind TEXT NOT NULL CHECK (char_length(kind) BETWEEN 1 AND 40),
    user_id BIGINT REFERENCES users(id) ON DELETE SET NULL,
    user_email TEXT NOT NULL DEFAULT '',
    undone_by_email TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    undone_at TIMESTAMPTZ,
    UNIQUE (workspace_id, id)
);
CREATE INDEX list_imports_recent ON list_imports(workspace_id, kind, id DESC);

CREATE TABLE list_import_records (
    list_import_id BIGINT NOT NULL,
    workspace_id BIGINT NOT NULL,
    record_id BIGINT NOT NULL,
    stamp TEXT NOT NULL,
    -- left: the list was undone, but this record had been changed or used.
    state TEXT NOT NULL DEFAULT 'added' CHECK (state IN ('added', 'undone', 'left')),
    PRIMARY KEY (list_import_id, record_id),
    FOREIGN KEY (workspace_id, list_import_id) REFERENCES list_imports(workspace_id, id) ON DELETE CASCADE
);
