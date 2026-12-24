-- An owner can take a made-to-order dish off sale for now, as when the kitchen
-- runs out, and put it back with one tap (#1158). Only made-to-order products
-- use it: a tracked product is sold out when its stock is.
ALTER TABLE products ADD COLUMN IF NOT EXISTS sold_out BOOLEAN NOT NULL DEFAULT false;
