-- Existing products remain independent sellable items until grouped.
CREATE TABLE product_families (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    name TEXT NOT NULL CHECK (length(btrim(name)) BETWEEN 1 AND 120),
    UNIQUE (workspace_id, id)
);
CREATE UNIQUE INDEX product_family_name ON product_families(workspace_id, lower(name));

ALTER TABLE products
    ADD COLUMN family_id BIGINT,
    ADD COLUMN variant TEXT NOT NULL DEFAULT '' CHECK (length(variant) <= 120),
    ADD COLUMN manufacturer TEXT NOT NULL DEFAULT '' CHECK (length(manufacturer) <= 120),
    ADD COLUMN part_number TEXT NOT NULL DEFAULT '' CHECK (length(part_number) <= 80),
    ADD COLUMN attributes JSONB NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(attributes) = 'object'),
    ADD CONSTRAINT products_family_fk FOREIGN KEY (workspace_id, family_id)
        REFERENCES product_families(workspace_id, id),
    ADD CONSTRAINT product_variant_pair CHECK (
        (family_id IS NULL AND variant = '') OR (family_id IS NOT NULL AND btrim(variant) <> '')
    );
CREATE UNIQUE INDEX product_variant_unique ON products(workspace_id, family_id, lower(variant))
    WHERE family_id IS NOT NULL;
