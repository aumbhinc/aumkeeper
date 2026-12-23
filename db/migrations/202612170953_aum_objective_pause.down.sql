-- Paused objectives go back to running so the old constraint holds; the
-- worker then carries them on.
UPDATE aum_objectives SET status = 'running' WHERE status = 'paused';
DELETE FROM aum_objective_events WHERE event IN ('paused', 'resumed');

ALTER TABLE aum_objectives DROP CONSTRAINT IF EXISTS aum_objectives_status_check;
ALTER TABLE aum_objectives ADD CONSTRAINT aum_objectives_status_check
    CHECK (status IN ('running', 'succeeded', 'failed', 'cancelled'));

ALTER TABLE aum_objective_events DROP CONSTRAINT IF EXISTS aum_objective_events_event_check;
ALTER TABLE aum_objective_events ADD CONSTRAINT aum_objective_events_event_check
    CHECK (event IN ('created', 'dispatched', 'succeeded', 'retry_scheduled', 'failed', 'skipped',
        'recovered', 'released', 'awaiting_approval', 'approved', 'rejected', 'cancelled', 'late_result',
        'objective_succeeded', 'objective_failed'));
