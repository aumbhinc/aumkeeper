-- Handoffs: an unfinished checklist step passed to the next shift. The
-- checklist names are copied so the record still reads correctly after the
-- list is edited or archived.
CREATE TABLE IF NOT EXISTS checklist_handoffs (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    item_id BIGINT REFERENCES checklist_items(id) ON DELETE SET NULL,
    day DATE NOT NULL,
    checklist_name TEXT NOT NULL CHECK (char_length(btrim(checklist_name)) BETWEEN 1 AND 60),
    item_title TEXT NOT NULL CHECK (char_length(btrim(item_title)) BETWEEN 1 AND 200),
    note TEXT NOT NULL CHECK (char_length(btrim(note)) BETWEEN 1 AND 280),
    created_by BIGINT REFERENCES users(id) ON DELETE SET NULL,
    created_by_name TEXT NOT NULL DEFAULT '' CHECK (char_length(created_by_name) <= 120),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    resolved_by BIGINT REFERENCES users(id) ON DELETE SET NULL,
    resolved_by_name TEXT NOT NULL DEFAULT '' CHECK (char_length(resolved_by_name) <= 120),
    resolved_at TIMESTAMPTZ
);
-- One open handoff per step: a retried form post cannot create a second one.
CREATE UNIQUE INDEX IF NOT EXISTS idx_checklist_handoffs_open_item ON checklist_handoffs(item_id) WHERE resolved_at IS NULL AND item_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_checklist_handoffs_open ON checklist_handoffs(workspace_id, created_at, id) WHERE resolved_at IS NULL;
