-- Recurring checklists (opening, closing): the same short list every
-- business day. Ticks are kept per day, so yesterday's record stays.
CREATE TABLE IF NOT EXISTS checklists (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    name TEXT NOT NULL CHECK (char_length(btrim(name)) BETWEEN 1 AND 60),
    position INT NOT NULL DEFAULT 0,
    -- Archived lists stop showing but keep their history.
    archived BOOLEAN NOT NULL DEFAULT FALSE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_checklists_workspace ON checklists(workspace_id, position, id) WHERE NOT archived;

CREATE TABLE IF NOT EXISTS checklist_items (
    id BIGSERIAL PRIMARY KEY,
    checklist_id BIGINT NOT NULL REFERENCES checklists(id) ON DELETE CASCADE,
    title TEXT NOT NULL CHECK (char_length(btrim(title)) BETWEEN 1 AND 200),
    position INT NOT NULL DEFAULT 0,
    -- An item removed from the list is archived, so past ticks keep their title.
    archived BOOLEAN NOT NULL DEFAULT FALSE
);
CREATE INDEX IF NOT EXISTS idx_checklist_items_list ON checklist_items(checklist_id, position, id) WHERE NOT archived;

-- One tick per item per business day.
CREATE TABLE IF NOT EXISTS checklist_ticks (
    item_id BIGINT NOT NULL REFERENCES checklist_items(id) ON DELETE CASCADE,
    day DATE NOT NULL,
    done_by BIGINT REFERENCES users(id) ON DELETE SET NULL,
    done_by_name TEXT NOT NULL DEFAULT '' CHECK (char_length(done_by_name) <= 120),
    done_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (item_id, day)
);
