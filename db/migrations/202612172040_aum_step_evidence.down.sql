-- Drops step evidence. Steps and runs keep their status and output; only
-- the record of what each one checked is lost.
ALTER TABLE aum_objective_events DROP COLUMN IF EXISTS evidence;
ALTER TABLE aum_objective_tasks DROP COLUMN IF EXISTS evidence;
ALTER TABLE aum_executions DROP COLUMN IF EXISTS evidence;
