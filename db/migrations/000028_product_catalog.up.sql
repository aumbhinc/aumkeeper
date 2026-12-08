-- Products as the source of truth for selling: brand, lifecycle status,
-- barcodes, pack sizes (6-pack, case) sharing one stock count, wholesale
-- prices, quantity price tiers, stock history and a change log.

ALTER TABLE products ADD COLUMN IF NOT EXISTS brand TEXT NOT NULL DEFAULT '';
-- NULL means wholesale customers pay the retail price.
ALTER TABLE products ADD COLUMN IF NOT EXISTS wholesale_price NUMERIC(12,2);
ALTER TABLE products DROP CONSTRAINT IF EXISTS products_wholesale_price_check;
ALTER TABLE products ADD CONSTRAINT products_wholesale_price_check CHECK (wholesale_price IS NULL OR wholesale_price >= 0);

-- Lifecycle. Only active products can be sold.
UPDATE products SET status = 'inactive'
WHERE status NOT IN ('draft', 'active', 'inactive', 'discontinued', 'archived');
ALTER TABLE products DROP CONSTRAINT IF EXISTS products_status_check;
ALTER TABLE products ADD CONSTRAINT products_status_check
    CHECK (status IN ('draft', 'active', 'inactive', 'discontinued', 'archived'));
CREATE INDEX IF NOT EXISTS idx_products_workspace_brand ON products(workspace_id, lower(brand)) WHERE brand <> '';

-- Pack sizes: a 6-pack is 6 of the product's units. Stock is only ever
-- counted in the product's own unit; selling a pack takes units × packs.
CREATE TABLE IF NOT EXISTS product_packs (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    product_id BIGINT NOT NULL REFERENCES products(id) ON DELETE CASCADE,
    name TEXT NOT NULL CHECK (name <> '' AND char_length(name) <= 60),
    units INTEGER NOT NULL CHECK (units >= 2 AND units <= 100000),
    price NUMERIC(12,2) NOT NULL CHECK (price >= 0),
    wholesale_price NUMERIC(12,2) CHECK (wholesale_price IS NULL OR wholesale_price >= 0),
    active BOOLEAN NOT NULL DEFAULT TRUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_product_packs_units ON product_packs(product_id, units);

-- Scannable codes: barcodes for the product or one of its packs, and SKUs
-- for packs. A code means one thing in a workspace.
CREATE TABLE IF NOT EXISTS product_codes (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    product_id BIGINT NOT NULL REFERENCES products(id) ON DELETE CASCADE,
    pack_id BIGINT REFERENCES product_packs(id) ON DELETE CASCADE,
    kind TEXT NOT NULL CHECK (kind IN ('barcode', 'sku')),
    code TEXT NOT NULL CHECK (code <> '' AND char_length(code) <= 64 AND code !~ '\s'),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_product_codes_code ON product_codes(workspace_id, code);
CREATE INDEX IF NOT EXISTS idx_product_codes_product ON product_codes(product_id);

-- Lower prices for larger quantities: from min_qty of the product (or of
-- one of its packs) on a line, each costs price.
CREATE TABLE IF NOT EXISTS price_tiers (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    product_id BIGINT NOT NULL REFERENCES products(id) ON DELETE CASCADE,
    pack_id BIGINT REFERENCES product_packs(id) ON DELETE CASCADE,
    min_qty INTEGER NOT NULL CHECK (min_qty >= 2 AND min_qty <= 100000),
    price NUMERIC(12,2) NOT NULL CHECK (price >= 0)
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_price_tiers_qty ON price_tiers(product_id, COALESCE(pack_id, 0), min_qty);

-- Customers buy at retail or wholesale prices.
ALTER TABLE customers ADD COLUMN IF NOT EXISTS price_level TEXT NOT NULL DEFAULT 'retail';
ALTER TABLE customers DROP CONSTRAINT IF EXISTS customers_price_level_check;
ALTER TABLE customers ADD CONSTRAINT customers_price_level_check CHECK (price_level IN ('retail', 'wholesale'));

-- Order lines remember the pack sold and why the price was what it was.
-- Stock taken = quantity × pack_units.
ALTER TABLE order_items ADD COLUMN IF NOT EXISTS pack_id BIGINT REFERENCES product_packs(id) ON DELETE SET NULL;
ALTER TABLE order_items ADD COLUMN IF NOT EXISTS pack_units INTEGER NOT NULL DEFAULT 1;
ALTER TABLE order_items ADD COLUMN IF NOT EXISTS price_note TEXT NOT NULL DEFAULT '';
ALTER TABLE order_items DROP CONSTRAINT IF EXISTS order_items_pack_units_check;
ALTER TABLE order_items ADD CONSTRAINT order_items_pack_units_check CHECK (pack_units >= 1);

-- Every change to stock, with the balance after it.
CREATE TABLE IF NOT EXISTS stock_movements (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    product_id BIGINT NOT NULL REFERENCES products(id) ON DELETE CASCADE,
    change INTEGER NOT NULL CHECK (change <> 0),
    balance INTEGER NOT NULL CHECK (balance >= 0),
    reason TEXT NOT NULL CHECK (reason IN ('opening', 'sale', 'cancelled', 'received', 'counted', 'damaged', 'returned', 'correction')),
    note TEXT NOT NULL DEFAULT '' CHECK (char_length(note) <= 500),
    order_id BIGINT REFERENCES orders(id) ON DELETE SET NULL,
    user_id BIGINT REFERENCES users(id) ON DELETE SET NULL,
    user_email TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_stock_movements_product ON stock_movements(product_id, id DESC);

-- Stock on hand before history began.
INSERT INTO stock_movements (workspace_id, product_id, change, balance, reason, note, created_at)
SELECT p.workspace_id, p.id, p.stock_quantity, p.stock_quantity, 'opening', 'Stock before history began', p.created_at
FROM products p
WHERE p.stock_quantity > 0
  AND NOT EXISTS (SELECT 1 FROM stock_movements m WHERE m.product_id = p.id);

-- Who changed what on a product (prices, cost, status, details).
CREATE TABLE IF NOT EXISTS product_events (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    product_id BIGINT NOT NULL REFERENCES products(id) ON DELETE CASCADE,
    summary TEXT NOT NULL CHECK (summary <> ''),
    user_id BIGINT REFERENCES users(id) ON DELETE SET NULL,
    user_email TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS idx_product_events_product ON product_events(product_id, id DESC);
