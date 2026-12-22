-- First-sale rehearsal tour (#1177, slice 1).
--
-- One row per owner or admin who has seen, skipped or finished the
-- "first sale in five minutes" tour on the dashboard. The steps tick from the
-- business's own records (any product; a completed sale); this table only
-- remembers the person's choices. No row means "never shown".
CREATE TABLE first_sale_tour (
    workspace_id   BIGINT      NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    user_id        BIGINT      NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    skipped_at     TIMESTAMPTZ,
    report_seen_at TIMESTAMPTZ,
    PRIMARY KEY (workspace_id, user_id)
);
