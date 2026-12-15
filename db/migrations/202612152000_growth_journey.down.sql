ALTER TABLE growth_conversion_events DROP COLUMN IF EXISTS entry_path;
ALTER TABLE users DROP COLUMN IF EXISTS signup_entry;
DROP TABLE IF EXISTS growth_journey_counts;
