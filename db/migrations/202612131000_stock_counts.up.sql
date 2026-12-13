-- Physical shelf counts (#432). A manager counts some products, reviews
-- expected vs counted, and posts the differences as 'counted' stock
-- movements. The original count is kept after posting.
CREATE TABLE IF NOT EXISTS stock_counts (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    status TEXT NOT NULL DEFAULT 'draft' CHECK (status IN ('draft', 'posted', 'discarded')),
    note TEXT NOT NULL DEFAULT '' CHECK (char_length(note) <= 300),
    created_by BIGINT REFERENCES users(id) ON DELETE SET NULL,
    created_email TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    posted_by BIGINT REFERENCES users(id) ON DELETE SET NULL,
    posted_email TEXT NOT NULL DEFAULT '',
    posted_at TIMESTAMPTZ,
    -- A one-time key from the count form: submitting it twice saves one count.
    client_token TEXT NOT NULL DEFAULT '' CHECK (char_length(client_token) <= 64),
    CHECK ((status = 'posted') = (posted_at IS NOT NULL))
);
CREATE INDEX IF NOT EXISTS idx_stock_counts_workspace ON stock_counts(workspace_id, id DESC);
CREATE UNIQUE INDEX IF NOT EXISTS idx_stock_counts_token ON stock_counts(workspace_id, client_token) WHERE client_token <> '';

-- One line per counted product. expected and last_movement_id are the
-- stock and its latest movement when the product was counted, so sales or
-- deliveries after the count can be told apart from the variance.
CREATE TABLE IF NOT EXISTS stock_count_lines (
    count_id BIGINT NOT NULL REFERENCES stock_counts(id) ON DELETE CASCADE,
    product_id BIGINT NOT NULL REFERENCES products(id) ON DELETE CASCADE,
    expected INTEGER NOT NULL CHECK (expected >= 0),
    counted INTEGER NOT NULL CHECK (counted >= 0),
    last_movement_id BIGINT NOT NULL DEFAULT 0,
    counted_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    -- Set when posted: the change applied and the movement it made.
    applied_change INTEGER,
    movement_id BIGINT REFERENCES stock_movements(id) ON DELETE SET NULL,
    PRIMARY KEY (count_id, product_id)
);
