-- #1529: a made-to-order dish can list the tracked products it uses.
-- Selling it takes them out of stock at their recorded cost. A dish with
-- no list is unchanged: its cost stays an estimate, for reports only.
CREATE TABLE IF NOT EXISTS dish_ingredients (
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    dish_id BIGINT NOT NULL,
    ingredient_id BIGINT NOT NULL,
    -- Stock units of the ingredient that one dish uses.
    units INTEGER NOT NULL CHECK (units BETWEEN 1 AND 1000),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (dish_id, ingredient_id),
    CHECK (dish_id <> ingredient_id),
    FOREIGN KEY (workspace_id, dish_id) REFERENCES products(workspace_id, id) ON DELETE CASCADE,
    FOREIGN KEY (workspace_id, ingredient_id) REFERENCES products(workspace_id, id)
);
CREATE INDEX IF NOT EXISTS idx_dish_ingredients_ingredient ON dish_ingredients(workspace_id, ingredient_id);

-- What a sold line used, as it was then. A void or cancel puts back
-- exactly units_taken. The rest of units was not on the books, so it took
-- no stock and has no booked cost.
CREATE TABLE IF NOT EXISTS order_item_ingredients (
    item_id BIGINT NOT NULL REFERENCES order_items(id) ON DELETE CASCADE,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    product_id BIGINT NOT NULL,
    name TEXT NOT NULL,
    units INTEGER NOT NULL CHECK (units > 0),
    units_taken INTEGER NOT NULL CHECK (units_taken BETWEEN 0 AND units),
    -- NULL when the ingredient had no cost recorded.
    unit_cost_cents BIGINT CHECK (unit_cost_cents > 0),
    PRIMARY KEY (item_id, product_id),
    FOREIGN KEY (workspace_id, product_id) REFERENCES products(workspace_id, id)
);
CREATE INDEX IF NOT EXISTS idx_order_item_ingredients_product ON order_item_ingredients(workspace_id, product_id);

-- The two parts of such a line's cost, for the whole line. Both are NULL on
-- every other line. ingredient_cost_cents is what the books take: units
-- taken at their recorded cost. ingredient_estimate_cents is the rest, for
-- reports only, and NULL when an ingredient's cost is not known.
ALTER TABLE order_items ADD COLUMN IF NOT EXISTS ingredient_cost_cents BIGINT;
ALTER TABLE order_items ADD COLUMN IF NOT EXISTS ingredient_estimate_cents BIGINT;
