-- First-sale rehearsal tour (#1177, slice 1).
--
-- One row per owner or admin who has skipped, replayed or finished the
-- "first sale in five minutes" tour on the dashboard. The steps tick from the
-- business's own records (products, orders); this table only remembers the
-- person's choices. No row means "never touched": the tour starts from the
-- business's existing records.
--
-- started_at is when the tour (re)started; only products and orders created
-- from then on count, which is how Replay starts again from step 1.
CREATE TABLE first_sale_tour (
    workspace_id   BIGINT      NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    user_id        BIGINT      NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    started_at     TIMESTAMPTZ NOT NULL DEFAULT 'epoch',
    skipped_at     TIMESTAMPTZ,
    report_seen_at TIMESTAMPTZ,
    PRIMARY KEY (workspace_id, user_id)
);
