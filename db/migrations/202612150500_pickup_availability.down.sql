DROP TABLE IF EXISTS storefront_pickup_closures;
DROP TABLE IF EXISTS storefront_pickup_hours;
ALTER TABLE storefronts
    DROP COLUMN IF EXISTS pickup_cutoff_minutes,
    DROP COLUMN IF EXISTS pickup_prep_minutes,
    DROP COLUMN IF EXISTS pickup_paused;
