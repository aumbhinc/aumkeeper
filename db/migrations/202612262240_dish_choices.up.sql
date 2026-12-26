-- Dishes, part 1 (#1555): choices on a dish.
--
-- A group asks one question about a product: a required choice ("Which
-- side?", exactly one) or optional extras ("Extras", up to max_picks, any
-- number when NULL). Each choice may cost more, in integer cents.
--
-- What a customer chose is copied onto the order line when it is sold
-- (order_item_choices: the question, the choice and its price then), so
-- changing or removing a choice never changes a past order. Choices are
-- archived, never deleted, once anything was sold with them.
CREATE TABLE IF NOT EXISTS product_choice_groups (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    product_id BIGINT NOT NULL,
    name TEXT NOT NULL CHECK (length(btrim(name)) BETWEEN 1 AND 60),
    required BOOLEAN NOT NULL,
    max_picks SMALLINT CHECK (max_picks IS NULL OR max_picks BETWEEN 1 AND 20),
    position SMALLINT NOT NULL DEFAULT 0,
    archived_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (workspace_id, id),
    FOREIGN KEY (workspace_id, product_id) REFERENCES products(workspace_id, id) ON DELETE CASCADE,
    -- A required choice is exactly one.
    CHECK (NOT required OR max_picks IS NULL)
);
CREATE INDEX IF NOT EXISTS idx_product_choice_groups_product ON product_choice_groups(workspace_id, product_id) WHERE archived_at IS NULL;

CREATE TABLE IF NOT EXISTS product_choices (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL,
    group_id BIGINT NOT NULL,
    name TEXT NOT NULL CHECK (length(btrim(name)) BETWEEN 1 AND 60),
    price_cents BIGINT NOT NULL DEFAULT 0 CHECK (price_cents BETWEEN 0 AND 100000000),
    position SMALLINT NOT NULL DEFAULT 0,
    archived_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (workspace_id, id),
    FOREIGN KEY (workspace_id, group_id) REFERENCES product_choice_groups(workspace_id, id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_product_choices_group ON product_choices(group_id) WHERE archived_at IS NULL;

-- What was chosen on an order line, as it was when sold. The line's unit
-- price already includes price_cents of every choice on it.
CREATE TABLE IF NOT EXISTS order_item_choices (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    order_item_id BIGINT NOT NULL REFERENCES order_items(id) ON DELETE CASCADE,
    choice_id BIGINT,
    group_name TEXT NOT NULL,
    choice_name TEXT NOT NULL,
    price_cents BIGINT NOT NULL CHECK (price_cents >= 0),
    FOREIGN KEY (workspace_id, choice_id) REFERENCES product_choices(workspace_id, id)
);
CREATE INDEX IF NOT EXISTS idx_order_item_choices_item ON order_item_choices(order_item_id);
