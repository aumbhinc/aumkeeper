-- Quote request alerts to the owner go through the same durable, retried
-- email queue as pickup order emails (#1311): recorded with the request,
-- retried with backoff, never sent twice, and not lost on a restart.
-- A row is about either an order or a quote request, never both.
ALTER TABLE pickup_notifications ALTER COLUMN order_id DROP NOT NULL;
ALTER TABLE pickup_notifications
    ADD COLUMN inquiry_id bigint REFERENCES service_inquiries(id) ON DELETE CASCADE;
ALTER TABLE pickup_notifications DROP CONSTRAINT IF EXISTS pickup_notifications_event_check;
ALTER TABLE pickup_notifications ADD CONSTRAINT pickup_notifications_event_check
    CHECK (event IN ('received', 'store_received', 'ready', 'cancelled', 'collected', 'quote_received'));
ALTER TABLE pickup_notifications ADD CONSTRAINT pickup_notifications_subject CHECK (
    (event = 'quote_received' AND inquiry_id IS NOT NULL AND order_id IS NULL)
    OR (event <> 'quote_received' AND order_id IS NOT NULL AND inquiry_id IS NULL));
-- One alert per quote request.
CREATE UNIQUE INDEX pickup_notifications_inquiry_once
    ON pickup_notifications(inquiry_id, event) WHERE inquiry_id IS NOT NULL;
