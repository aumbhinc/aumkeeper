-- Where an order was placed: at the counter, or through the online store.
ALTER TABLE orders ADD COLUMN IF NOT EXISTS channel TEXT NOT NULL DEFAULT 'counter';
ALTER TABLE orders DROP CONSTRAINT IF EXISTS orders_channel_check;
ALTER TABLE orders ADD CONSTRAINT orders_channel_check CHECK (channel IN ('counter', 'online_pickup'));

-- Orders placed before this column existed: label the ones that carry the
-- online pickup price note.
UPDATE orders o
SET channel = 'online_pickup'
WHERE EXISTS (
    SELECT 1 FROM order_items i
    WHERE i.order_id = o.id AND i.price_note = 'Online pickup'
);
