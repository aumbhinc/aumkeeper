-- #627: a product import is kept from upload to result, so thousands of rows
-- are added in the background, an interrupted import continues where it
-- stopped, and the owner can see past imports and undo one.
CREATE TABLE product_imports (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    user_id BIGINT REFERENCES users(id) ON DELETE SET NULL,
    user_email TEXT NOT NULL DEFAULT '',
    file_name TEXT NOT NULL DEFAULT '' CHECK (char_length(file_name) <= 200),
    status TEXT NOT NULL DEFAULT 'draft'
        CHECK (status IN ('draft', 'queued', 'running', 'done', 'failed', 'undoing', 'undone')),
    -- The rows read from the file (gzip), cleared once the import is over.
    file BYTEA,
    -- Which column is which, when the owner changed it.
    mapping JSONB NOT NULL DEFAULT '{}',
    -- Goes up with each change of mapping: what is added is what was shown.
    revision INTEGER NOT NULL DEFAULT 1,
    total_rows INTEGER NOT NULL DEFAULT 0,
    created INTEGER NOT NULL DEFAULT 0,
    skipped INTEGER NOT NULL DEFAULT 0,
    failed INTEGER NOT NULL DEFAULT 0,
    removed INTEGER NOT NULL DEFAULT 0,
    attempts INTEGER NOT NULL DEFAULT 0,
    -- The machine working on it. Another takes over after lease_until.
    lease_token TEXT NOT NULL DEFAULT '',
    lease_until TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    started_at TIMESTAMPTZ,
    finished_at TIMESTAMPTZ,
    UNIQUE (workspace_id, id)
);
CREATE INDEX product_imports_recent ON product_imports(workspace_id, id DESC);
-- One import at a time in a business; also what the worker looks for.
CREATE UNIQUE INDEX product_imports_active ON product_imports(workspace_id)
    WHERE status IN ('queued', 'running', 'undoing');

-- What happened to each row.
CREATE TABLE product_import_rows (
    workspace_id BIGINT NOT NULL,
    import_id BIGINT NOT NULL,
    position INTEGER NOT NULL,
    line INTEGER NOT NULL,
    name TEXT NOT NULL DEFAULT '',
    sku TEXT NOT NULL DEFAULT '',
    outcome TEXT NOT NULL CHECK (outcome IN ('created', 'skipped', 'failed')),
    reason TEXT NOT NULL DEFAULT '',
    product_id BIGINT REFERENCES products(id) ON DELETE SET NULL,
    PRIMARY KEY (import_id, position),
    FOREIGN KEY (workspace_id, import_id) REFERENCES product_imports(workspace_id, id) ON DELETE CASCADE
);
CREATE INDEX product_import_rows_product ON product_import_rows(product_id) WHERE product_id IS NOT NULL;

-- Each new product checks its codes against the catalog, ignoring case.
-- Without these that read the whole catalog for every product.
CREATE INDEX IF NOT EXISTS idx_products_upper_sku ON products(workspace_id, upper(sku));
CREATE INDEX IF NOT EXISTS idx_product_codes_upper_code ON product_codes(workspace_id, upper(code));
