ALTER TABLE storefronts
    ADD COLUMN pickup_address text NOT NULL DEFAULT '' CHECK (length(pickup_address) <= 320),
    ADD COLUMN public_phone text NOT NULL DEFAULT '' CHECK (length(public_phone) <= 40),
    ADD COLUMN arrival_instructions text NOT NULL DEFAULT '' CHECK (length(arrival_instructions) <= 1000),
    ADD COLUMN legacy_pickup boolean NOT NULL DEFAULT false;

-- Existing live shops keep accepting pickup while their owners add an address.
UPDATE storefronts SET legacy_pickup = true WHERE enabled;

CREATE TABLE storefront_brand_images (
    workspace_id bigint NOT NULL REFERENCES storefronts(workspace_id) ON DELETE CASCADE,
    kind text NOT NULL CHECK (kind IN ('logo', 'banner')),
    content_type text NOT NULL CHECK (content_type IN ('image/jpeg', 'image/png', 'image/gif', 'image/webp')),
    image_data bytea NOT NULL CHECK (octet_length(image_data) BETWEEN 1 AND 5242880),
    PRIMARY KEY (workspace_id, kind)
);

ALTER TABLE pickup_workflows ADD COLUMN pickup_details jsonb;
