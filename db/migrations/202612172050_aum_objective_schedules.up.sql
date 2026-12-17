-- Recurring objectives for Aum (#647). A schedule keeps a plan and a simple
-- recurrence (daily, or weekly on chosen weekdays, at a local HH:MM in the
-- business's time zone). A worker submits each due run through the
-- objective engine under the key aumsched-<schedule>-<run time>, so a run
-- submitted twice (two workers, or a restart before next_run_at moved)
-- returns the objective already made instead of making a second one.
CREATE TABLE aum_objective_schedules (
    id bigserial PRIMARY KEY,
    workspace_id bigint NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    created_by bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    title text NOT NULL CHECK (length(title) BETWEEN 1 AND 120),
    -- The plan as Plan.Normalize returned it.
    plan jsonb NOT NULL CHECK (jsonb_typeof(plan) = 'object'),
    frequency text NOT NULL CHECK (frequency IN ('daily', 'weekly')),
    -- Bit 0 is Sunday ... bit 6 is Saturday; weekly schedules need one.
    weekdays smallint NOT NULL DEFAULT 0 CHECK (weekdays BETWEEN 0 AND 127),
    -- Local wall-clock time of day, in minutes after midnight.
    at_minute smallint NOT NULL CHECK (at_minute BETWEEN 0 AND 1439),
    -- The IANA zone next_run_at was last computed in.
    time_zone text NOT NULL CHECK (length(time_zone) BETWEEN 1 AND 100),
    next_run_at timestamptz NOT NULL,
    last_run_at timestamptz,
    last_objective_id bigint,
    paused boolean NOT NULL DEFAULT false,
    -- Why the worker paused or skipped a run, shown as is; empty when fine.
    note text NOT NULL DEFAULT '' CHECK (length(note) <= 300),
    created_at timestamptz NOT NULL DEFAULT NOW(),
    updated_at timestamptz NOT NULL DEFAULT NOW(),
    CHECK (frequency = 'daily' OR weekdays > 0)
);
CREATE INDEX idx_aum_objective_schedules_workspace ON aum_objective_schedules(workspace_id, id);
CREATE INDEX idx_aum_objective_schedules_due ON aum_objective_schedules(next_run_at) WHERE NOT paused;
