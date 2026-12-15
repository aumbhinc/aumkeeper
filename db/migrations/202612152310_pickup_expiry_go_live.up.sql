-- Safe go-live for expiring unaccepted online pickup orders (#527).
--
-- 1. The moment this migration was applied is recorded once. Only orders
--    placed at or after it are ever expired automatically, so the backlog
--    that existed before this shipped is never cancelled or emailed.
CREATE TABLE pickup_expiry_go_live (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    go_live_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
INSERT INTO pickup_expiry_go_live DEFAULT VALUES;

CREATE FUNCTION keep_pickup_expiry_go_live() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'The pickup expiry go-live time is fixed once recorded';
END $$;
CREATE TRIGGER keep_pickup_expiry_go_live BEFORE UPDATE OR DELETE ON pickup_expiry_go_live
    FOR EACH ROW EXECUTE FUNCTION keep_pickup_expiry_go_live();

-- 2. A dedicated marker for "cancelled by the system because nobody
--    accepted it", set only by the expiry code path. The customer email
--    reads this instead of a staff-forgeable event key prefix.
ALTER TABLE pickup_workflows ADD COLUMN expired_by_system_at timestamptz;
UPDATE pickup_workflows p SET expired_by_system_at = COALESCE(p.declined_at, NOW())
WHERE EXISTS (SELECT 1 FROM pickup_events e WHERE e.order_id = p.order_id AND e.actor_label = 'system: expiry'
              AND e.event_key LIKE 'expire-unaccepted-%');

-- 3. The expiry scan walks open online pickup orders oldest first.
CREATE INDEX orders_pickup_unaccepted_scan ON orders (created_at, id)
    WHERE channel = 'online_pickup' AND status = 'open';
