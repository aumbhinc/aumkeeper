DELETE FROM growth_conversion_events WHERE event_type IN ('first_product_photo', 'went_online');
ALTER TABLE growth_conversion_events DROP COLUMN IF EXISTS seconds_from_signin;
ALTER TABLE growth_conversion_events DROP CONSTRAINT IF EXISTS growth_conversion_events_event_type_check;
ALTER TABLE growth_conversion_events ADD CONSTRAINT growth_conversion_events_event_type_check
    CHECK (event_type IN ('workspace_created', 'first_paid_sale', 'in_person_plan_activated'));
