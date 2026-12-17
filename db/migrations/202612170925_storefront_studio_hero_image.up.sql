-- Store Studio hero picture (#925): the owner's unpublished banner. It lives
-- apart from storefront_brand_images, which customers see, so choosing a
-- picture in Studio never changes the live store. Publishing the draft
-- copies it over the live banner (internal/repository, PublishStudioDraft);
-- discarding the draft deletes it. Same limits as the live images.
CREATE TABLE storefront_studio_hero_images (
    workspace_id bigint PRIMARY KEY REFERENCES storefronts(workspace_id) ON DELETE CASCADE,
    content_type text NOT NULL CHECK (content_type IN ('image/jpeg', 'image/png', 'image/gif', 'image/webp')),
    image_data bytea NOT NULL CHECK (octet_length(image_data) BETWEEN 1 AND 5242880),
    updated_at timestamptz NOT NULL DEFAULT now()
);
