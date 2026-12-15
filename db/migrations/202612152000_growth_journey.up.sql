-- Journey measurement (#409). Anonymous visits are daily counts per entry
-- path with no visitor id, cookie or IP. Activation and paid events stay in
-- growth_conversion_events; they only gain the page the sign-up began on.
CREATE TABLE growth_journey_counts (
    day DATE NOT NULL,
    entry_path TEXT NOT NULL CHECK (entry_path ~ '^[a-z0-9-]{1,48}$'),
    event_type TEXT NOT NULL CHECK (event_type IN ('landing_entry', 'demo_completed', 'tool_completed')),
    events BIGINT NOT NULL DEFAULT 1 CHECK (events > 0),
    PRIMARY KEY (day, entry_path, event_type)
);

ALTER TABLE users ADD COLUMN signup_entry TEXT CHECK (signup_entry IS NULL OR signup_entry ~ '^[a-z0-9-]{1,48}$');
ALTER TABLE growth_conversion_events ADD COLUMN entry_path TEXT CHECK (entry_path IS NULL OR entry_path ~ '^[a-z0-9-]{1,48}$');
