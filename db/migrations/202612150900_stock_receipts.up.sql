-- Deliveries received into stock (#434). One row per receipt: what was
-- counted in (single units or a pack size), the units it added, the cost
-- entered and the product cost before and after. Past sales keep the
-- cost snapshot on their order lines, so a receipt never rewrites them.
CREATE TABLE stock_receipts (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    product_id BIGINT NOT NULL,
    movement_id BIGINT REFERENCES stock_movements(id) ON DELETE SET NULL,
    pack_id BIGINT,
    pack_name TEXT NOT NULL DEFAULT '' CHECK (char_length(pack_name) <= 60),
    pack_units INTEGER NOT NULL DEFAULT 1 CHECK (pack_units >= 1),
    packs INTEGER NOT NULL CHECK (packs > 0),
    units INTEGER NOT NULL CHECK (units > 0 AND units = packs * pack_units),
    -- Cost as entered, per pack (or per unit), and per single unit. NULL
    -- when no cost was entered: the product cost is then unchanged.
    pack_cost NUMERIC(14,2) CHECK (pack_cost >= 0),
    unit_cost NUMERIC(16,4) CHECK (unit_cost >= 0),
    cost_before NUMERIC(12,2) NOT NULL CHECK (cost_before >= 0),
    cost_after NUMERIC(12,2) NOT NULL CHECK (cost_after >= 0),
    stock_before INTEGER NOT NULL CHECK (stock_before >= 0),
    vendor_ref TEXT NOT NULL DEFAULT '' CHECK (char_length(vendor_ref) <= 80),
    note TEXT NOT NULL DEFAULT '' CHECK (char_length(note) <= 500),
    -- A one-time key from the form: submitting it twice receives once.
    request_key TEXT NOT NULL CHECK (char_length(request_key) BETWEEN 16 AND 64),
    user_id BIGINT REFERENCES users(id) ON DELETE SET NULL,
    user_email TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (workspace_id, request_key),
    CHECK ((pack_cost IS NULL) = (unit_cost IS NULL)),
    FOREIGN KEY (workspace_id, product_id) REFERENCES products(workspace_id, id) ON DELETE CASCADE
);
CREATE INDEX stock_receipts_product ON stock_receipts(workspace_id, product_id, id DESC);
