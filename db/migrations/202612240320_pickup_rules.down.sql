DELETE FROM pickup_notifications WHERE event = 'collect_reminder';
ALTER TABLE pickup_notifications DROP CONSTRAINT IF EXISTS pickup_notifications_event_check;
ALTER TABLE pickup_notifications ADD CONSTRAINT pickup_notifications_event_check
    CHECK (event IN ('received', 'store_received', 'ready', 'cancelled', 'collected', 'quote_received'));
DROP TABLE IF EXISTS pickup_order_rules;
DROP TABLE IF EXISTS storefront_pickup_rules;
