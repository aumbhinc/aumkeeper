-- A small JPEG of each product picture, for lists and cards, so phones
-- don't download full-size photos. Filled when a picture is saved, or the
-- first time an older picture's thumbnail is asked for.
ALTER TABLE product_images ADD COLUMN IF NOT EXISTS thumb BYTEA
    CHECK (thumb IS NULL OR octet_length(thumb) BETWEEN 1 AND 524288);
