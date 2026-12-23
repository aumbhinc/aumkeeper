-- Whether a line took stock when it was sold. A cancel or return gives back
-- only what the sale took, even if the product's setting changed since.
-- Every line sold before this migration was tracked.
ALTER TABLE order_items ADD COLUMN IF NOT EXISTS stock_tracked BOOLEAN NOT NULL DEFAULT true;
