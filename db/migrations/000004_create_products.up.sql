CREATE TABLE IF NOT EXISTS products (
    id BIGSERIAL PRIMARY KEY,

    sku TEXT NOT NULL UNIQUE,

    -- Catalog
    name TEXT NOT NULL,
    description TEXT,
    category TEXT,
    unit TEXT NOT NULL DEFAULT 'each',

    -- Pricing
    price NUMERIC(12,2) NOT NULL DEFAULT 0 CHECK (price >= 0),
    cost NUMERIC(12,2) NOT NULL DEFAULT 0 CHECK (cost >= 0),

    -- Inventory
    stock_quantity INTEGER NOT NULL DEFAULT 0 CHECK (stock_quantity >= 0),
    reorder_level INTEGER NOT NULL DEFAULT 0 CHECK (reorder_level >= 0),

    status TEXT NOT NULL DEFAULT 'active',

    -- Audit Fields
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_products_name ON products(name);
CREATE INDEX IF NOT EXISTS idx_products_category ON products(category);
CREATE INDEX IF NOT EXISTS idx_products_status ON products(status);
