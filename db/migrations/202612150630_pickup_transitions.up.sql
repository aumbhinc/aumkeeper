-- One transition contract for online pickup orders (#524).
-- new (submitted, awaiting review) -> accepted (with an estimate) or
-- declined (cancelled with a reason); accepted -> preparing -> ready ->
-- collected; ready -> preparing corrects a mistake.
ALTER TABLE pickup_workflows DROP CONSTRAINT IF EXISTS pickup_workflows_stage_check;
ALTER TABLE pickup_workflows
    ADD CONSTRAINT pickup_workflows_stage_check
        CHECK (stage IN ('new', 'accepted', 'declined', 'preparing', 'ready', 'collected')),
    ADD COLUMN version integer NOT NULL DEFAULT 0,
    ADD COLUMN accepted_at timestamptz,
    ADD COLUMN estimate_at timestamptz,
    ADD COLUMN declined_at timestamptz,
    ADD COLUMN decline_reason text NOT NULL DEFAULT '' CHECK (length(decline_reason) <= 300),
    -- A handoff with money still owed, recorded by an owner or admin.
    ADD COLUMN unpaid_handoff_cents bigint CHECK (unpaid_handoff_cents > 0),
    ADD COLUMN unpaid_reason text NOT NULL DEFAULT '' CHECK (length(unpaid_reason) <= 300);

-- Every transition, append-only. event_key is the stable ID the page sent,
-- so a repeated submit returns the earlier result.
CREATE TABLE pickup_events (
    id bigserial PRIMARY KEY,
    workspace_id bigint NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    order_id integer NOT NULL REFERENCES orders(id) ON DELETE CASCADE,
    event_key text NOT NULL CHECK (length(event_key) BETWEEN 16 AND 64),
    action text NOT NULL CHECK (action IN ('accept', 'decline', 'prepare', 'ready', 'collect')),
    from_stage text NOT NULL,
    to_stage text NOT NULL,
    reason text NOT NULL DEFAULT '' CHECK (length(reason) <= 300),
    estimate_at timestamptz,
    unpaid_cents bigint,
    actor_user_id bigint REFERENCES users(id) ON DELETE SET NULL,
    actor_label text NOT NULL DEFAULT '',
    recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    UNIQUE (workspace_id, event_key)
);
CREATE INDEX pickup_events_order ON pickup_events (order_id, id);

CREATE OR REPLACE FUNCTION preserve_pickup_event() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' AND current_setting('aumkeeper.delete_workspace', true) = OLD.workspace_id::text THEN
        RETURN OLD;
    END IF;
    IF TG_OP = 'DELETE' AND NOT EXISTS (SELECT 1 FROM orders WHERE id = OLD.order_id) THEN
        RETURN OLD; -- the order itself was deleted
    END IF;
    RAISE EXCEPTION 'Pickup history is append-only';
END $$;
CREATE TRIGGER preserve_pickup_event BEFORE UPDATE OR DELETE ON pickup_events
    FOR EACH ROW EXECUTE FUNCTION preserve_pickup_event();

-- Backfill: every online pickup order gets a workflow row. Nothing is
-- queued, so no historical alerts are sent.
INSERT INTO pickup_workflows (order_id)
SELECT o.id FROM orders o
WHERE o.channel = 'online_pickup'
  AND NOT EXISTS (SELECT 1 FROM pickup_workflows p WHERE p.order_id = o.id);
