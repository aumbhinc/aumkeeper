-- Evidence for each finished step (#918). A tool reports what it checked,
-- what it found and which records it read; the executor keeps that with the
-- run (so a replayed run answers with the same evidence), and the objective
-- keeps it on the step and on the step's line in the audit trail. A step
-- with no evidence ran but verified nothing, and is shown that way.
-- Additive: older releases ignore these columns.
ALTER TABLE aum_executions ADD COLUMN evidence jsonb
    CHECK (evidence IS NULL OR jsonb_typeof(evidence) = 'array');
ALTER TABLE aum_objective_tasks ADD COLUMN evidence jsonb
    CHECK (evidence IS NULL OR jsonb_typeof(evidence) = 'array');
ALTER TABLE aum_objective_events ADD COLUMN evidence jsonb
    CHECK (evidence IS NULL OR jsonb_typeof(evidence) = 'array');
