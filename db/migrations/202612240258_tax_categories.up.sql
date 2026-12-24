-- Products taxed differently from the business's standard rate (#1536). The
-- owner names each category; AumKeeper creates none. A business with no rows
-- here works exactly as before.
CREATE TABLE tax_categories (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    name TEXT NOT NULL CHECK (name <> ''),
    -- Zero-rated and exempt sales both charge nothing, but are counted apart.
    kind TEXT NOT NULL CHECK (kind IN ('taxable', 'zero_rated', 'exempt')),
    rate NUMERIC(6,3) NOT NULL DEFAULT 0,
    -- A retired category is no longer offered. It is kept, never deleted.
    active BOOLEAN NOT NULL DEFAULT TRUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (workspace_id, id),
    CONSTRAINT tax_categories_rate CHECK (CASE WHEN kind = 'taxable' THEN rate > 0 AND rate <= 100 ELSE rate = 0 END)
);
CREATE UNIQUE INDEX tax_categories_name ON tax_categories (workspace_id, lower(name)) WHERE active;

-- NULL: the business's standard rate. The key holds both columns, so a
-- product can only have a category of its own business. NOT VALID: every
-- existing row is NULL, so skip the table scan.
ALTER TABLE products ADD COLUMN tax_category_id BIGINT;
ALTER TABLE products ADD CONSTRAINT products_tax_category
    FOREIGN KEY (workspace_id, tax_category_id) REFERENCES tax_categories (workspace_id, id) NOT VALID;
CREATE INDEX products_by_tax_category ON products (workspace_id, tax_category_id) WHERE tax_category_id IS NOT NULL;

-- How each line was taxed when it was sold, and its share of the order's net
-- sales and tax, in cents. An order's lines add up to total - tax and to
-- tax. tax_category is the name at the time, NULL for the standard rate.
-- All NULL: sold before this, or by the previous release during a deploy;
-- the order's single tax_rate then covers every line. Such an order never
-- has categories, because that release can't sell with them.
ALTER TABLE order_items
    ADD COLUMN tax_category TEXT,
    ADD COLUMN tax_kind TEXT,
    ADD COLUMN tax_rate NUMERIC(6,3),
    ADD COLUMN net_cents BIGINT,
    ADD COLUMN tax_cents BIGINT;
ALTER TABLE order_items ADD CONSTRAINT order_items_tax CHECK (
    CASE WHEN tax_kind IS NULL
        THEN tax_category IS NULL AND tax_rate IS NULL AND net_cents IS NULL AND tax_cents IS NULL
        ELSE tax_kind IN ('taxable', 'zero_rated', 'exempt') AND tax_rate IS NOT NULL AND tax_rate >= 0
             AND net_cents IS NOT NULL AND net_cents >= 0 AND tax_cents IS NOT NULL AND tax_cents >= 0
             AND (tax_kind = 'taxable' OR (tax_rate = 0 AND tax_cents = 0))
    END) NOT VALID;

-- What each returned line gave back. NULL as above.
ALTER TABLE sale_reversal_items ADD COLUMN net_cents BIGINT, ADD COLUMN tax_cents BIGINT;
ALTER TABLE sale_reversal_items ADD CONSTRAINT sale_reversal_items_tax CHECK (
    (net_cents IS NULL) = (tax_cents IS NULL) AND COALESCE(net_cents, 0) >= 0 AND COALESCE(tax_cents, 0) >= 0) NOT VALID;

-- Each sale's and each reversal's net and tax by how it was taxed. Amounts
-- are positive; reversal_id is NULL on a sale. For any order or reversal the
-- rows add up to its own net and tax, whichever release wrote it.
CREATE VIEW sale_tax_lines AS
SELECT o.workspace_id, o.id AS order_id, NULL::bigint AS reversal_id,
       i.tax_kind, i.tax_rate, i.tax_category, i.net_cents, i.tax_cents
FROM orders o JOIN order_items i ON i.order_id = o.id
WHERE i.net_cents IS NOT NULL
UNION ALL
SELECT o.workspace_id, o.id, NULL, 'taxable', o.tax_rate, NULL, ((o.total - o.tax) * 100)::bigint, (o.tax * 100)::bigint
FROM orders o
WHERE NOT EXISTS (SELECT 1 FROM order_items i WHERE i.order_id = o.id AND i.net_cents IS NOT NULL)
UNION ALL
SELECT o.workspace_id, o.id, r.id, COALESCE(i.tax_kind, 'taxable'), COALESCE(i.tax_rate, o.tax_rate), i.tax_category, ri.net_cents, ri.tax_cents
FROM sale_reversals r JOIN orders o ON o.id = r.order_id
JOIN sale_reversal_items ri ON ri.reversal_id = r.id JOIN order_items i ON i.id = ri.item_id
WHERE ri.net_cents IS NOT NULL
UNION ALL
SELECT o.workspace_id, o.id, r.id, 'taxable', o.tax_rate, NULL, r.net_cents, r.tax_cents
FROM sale_reversals r JOIN orders o ON o.id = r.order_id
WHERE NOT EXISTS (SELECT 1 FROM sale_reversal_items ri WHERE ri.reversal_id = r.id AND ri.net_cents IS NOT NULL);
