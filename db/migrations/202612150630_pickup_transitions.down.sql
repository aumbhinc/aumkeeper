DROP TABLE IF EXISTS pickup_events;
DROP FUNCTION IF EXISTS preserve_pickup_event();
UPDATE pickup_workflows SET stage = 'new' WHERE stage = 'accepted';
UPDATE pickup_workflows SET stage = 'new' WHERE stage = 'declined';
ALTER TABLE pickup_workflows DROP CONSTRAINT IF EXISTS pickup_workflows_stage_check;
ALTER TABLE pickup_workflows
    ADD CONSTRAINT pickup_workflows_stage_check CHECK (stage IN ('new', 'preparing', 'ready', 'collected')),
    DROP COLUMN IF EXISTS unpaid_reason,
    DROP COLUMN IF EXISTS unpaid_handoff_cents,
    DROP COLUMN IF EXISTS decline_reason,
    DROP COLUMN IF EXISTS declined_at,
    DROP COLUMN IF EXISTS estimate_at,
    DROP COLUMN IF EXISTS accepted_at,
    DROP COLUMN IF EXISTS version;
