-- Pause and resume a running Aum session (#953). A paused objective keeps
-- its steps as they are: nothing new is dispatched, steps already running
-- finish, and resuming carries on from there. The status and the audit
-- trail gain the values they need.
ALTER TABLE aum_objectives DROP CONSTRAINT IF EXISTS aum_objectives_status_check;
ALTER TABLE aum_objectives ADD CONSTRAINT aum_objectives_status_check
    CHECK (status IN ('running', 'paused', 'succeeded', 'failed', 'cancelled'));

ALTER TABLE aum_objective_events DROP CONSTRAINT IF EXISTS aum_objective_events_event_check;
ALTER TABLE aum_objective_events ADD CONSTRAINT aum_objective_events_event_check
    CHECK (event IN ('created', 'dispatched', 'succeeded', 'retry_scheduled', 'failed', 'skipped',
        'recovered', 'released', 'awaiting_approval', 'approved', 'rejected', 'cancelled', 'late_result',
        'objective_succeeded', 'objective_failed', 'paused', 'resumed'));
