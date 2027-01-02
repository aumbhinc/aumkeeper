-- One stock count, counted in several areas such as Display and Stock room
-- (#458). stock_count_lines stays what is posted: its counted is the sum of
-- the product's area lines, so a release from before areas posts the same.
CREATE TABLE IF NOT EXISTS stock_count_areas (
    id BIGSERIAL PRIMARY KEY,
    count_id BIGINT NOT NULL REFERENCES stock_counts(id) ON DELETE CASCADE,
    name TEXT NOT NULL CHECK (name <> '' AND char_length(name) <= 60),
    counted_by TEXT NOT NULL DEFAULT '',
    counted_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_stock_count_areas_name ON stock_count_areas(count_id, lower(name));

-- expected, last_movement_id and counted_at are those of the count the area
-- was saved with, as in stock_count_lines.
CREATE TABLE IF NOT EXISTS stock_count_area_lines (
    area_id BIGINT NOT NULL REFERENCES stock_count_areas(id) ON DELETE CASCADE,
    product_id BIGINT NOT NULL REFERENCES products(id) ON DELETE CASCADE,
    counted INTEGER NOT NULL CHECK (counted >= 0),
    expected INTEGER NOT NULL CHECK (expected >= 0),
    last_movement_id BIGINT NOT NULL DEFAULT 0,
    counted_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (area_id, product_id)
);
CREATE INDEX IF NOT EXISTS idx_stock_count_area_lines_product ON stock_count_area_lines(product_id);

-- The count that this one's areas were added to. It is closed as discarded.
ALTER TABLE stock_counts ADD COLUMN IF NOT EXISTS joined_into BIGINT REFERENCES stock_counts(id) ON DELETE SET NULL;
CREATE INDEX IF NOT EXISTS idx_stock_counts_joined ON stock_counts(joined_into) WHERE joined_into IS NOT NULL;
