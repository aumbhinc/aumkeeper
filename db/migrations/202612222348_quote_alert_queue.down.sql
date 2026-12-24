DELETE FROM pickup_notifications WHERE inquiry_id IS NOT NULL;
DROP INDEX IF EXISTS pickup_notifications_inquiry_once;
ALTER TABLE pickup_notifications DROP CONSTRAINT IF EXISTS pickup_notifications_subject;
ALTER TABLE pickup_notifications DROP CONSTRAINT IF EXISTS pickup_notifications_event_check;
ALTER TABLE pickup_notifications ADD CONSTRAINT pickup_notifications_event_check
    CHECK (event IN ('received', 'store_received', 'ready', 'cancelled', 'collected'));
ALTER TABLE pickup_notifications DROP COLUMN IF EXISTS inquiry_id;
ALTER TABLE pickup_notifications ALTER COLUMN order_id SET NOT NULL;
