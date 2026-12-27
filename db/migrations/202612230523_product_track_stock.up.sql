-- Made-to-order products (a dish cooked when it is ordered) are sold without
-- tracking stock (#1158). Every existing product stays tracked.
ALTER TABLE products ADD COLUMN IF NOT EXISTS track_stock BOOLEAN NOT NULL DEFAULT true;
