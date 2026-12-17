-- Drops saved step progress. A step that was part way through starts its
-- stages from the beginning the next time it runs.
ALTER TABLE aum_objective_tasks
    DROP COLUMN IF EXISTS checkpoint_at,
    DROP COLUMN IF EXISTS checkpoint,
    DROP COLUMN IF EXISTS checkpoint_stage;
