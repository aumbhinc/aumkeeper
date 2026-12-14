ALTER TABLE pickup_workflows DROP COLUMN IF EXISTS pickup_details;
DROP TABLE IF EXISTS storefront_brand_images;
ALTER TABLE storefronts
    DROP COLUMN IF EXISTS legacy_pickup,
    DROP COLUMN IF EXISTS arrival_instructions,
    DROP COLUMN IF EXISTS public_phone,
    DROP COLUMN IF EXISTS pickup_address;
