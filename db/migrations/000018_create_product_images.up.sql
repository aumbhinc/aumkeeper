-- One picture per product. Kept apart from products so listing the
-- catalog never loads image bytes. Images are checked by the application
-- (type, size, dimensions) before they are stored.
CREATE TABLE IF NOT EXISTS product_images (
    product_id BIGINT PRIMARY KEY REFERENCES products(id) ON DELETE CASCADE,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    content_type TEXT NOT NULL
        CHECK (content_type IN ('image/jpeg', 'image/png', 'image/gif', 'image/webp')),
    data BYTEA NOT NULL CHECK (octet_length(data) BETWEEN 1 AND 5242880),
    width INTEGER NOT NULL CHECK (width > 0),
    height INTEGER NOT NULL CHECK (height > 0),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_product_images_workspace ON product_images(workspace_id);
