-- Zero-friction onboarding funnel (#1204): a business records when it took
-- its first product photo and when it went online, with the seconds since
-- the owner used their sign-in link. Abandonment is a business with
-- workspace_created and no went_online. No personal data is added.
ALTER TABLE growth_conversion_events DROP CONSTRAINT IF EXISTS growth_conversion_events_event_type_check;
ALTER TABLE growth_conversion_events ADD CONSTRAINT growth_conversion_events_event_type_check
    CHECK (event_type IN ('workspace_created', 'first_paid_sale', 'in_person_plan_activated', 'first_product_photo', 'went_online'));
ALTER TABLE growth_conversion_events ADD COLUMN IF NOT EXISTS seconds_from_signin INTEGER
    CHECK (seconds_from_signin IS NULL OR seconds_from_signin >= 0);
