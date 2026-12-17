-- Checkpoints for long-running objective steps (#917). A step that does
-- its work in several stages saves its progress after each one, so when it
-- is run again after a crash, a restart or a retry it starts after the last
-- saved stage instead of from the beginning. Only the dispatch that holds
-- the task (status running at that attempt) may save; any worker may read.
-- Additive: older releases ignore these columns.
ALTER TABLE aum_objective_tasks
    ADD COLUMN checkpoint_stage text NOT NULL DEFAULT ''
        CHECK (checkpoint_stage = '' OR checkpoint_stage ~ '^[a-z][a-z0-9_]{0,63}$'),
    ADD COLUMN checkpoint jsonb,
    ADD COLUMN checkpoint_at timestamptz;
