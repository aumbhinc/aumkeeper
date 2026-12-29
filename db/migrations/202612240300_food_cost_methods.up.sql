-- How a business's food cost reaches its double-entry books (#1540). Every
-- choice is a new row and none is changed, so what was in force on a date, who
-- chose it and which accountant approved it stay on record. No row means the
-- owner hasn't chosen: nothing is posted, and reports say so.
CREATE TABLE IF NOT EXISTS food_cost_methods (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    method TEXT NOT NULL CONSTRAINT food_cost_methods_method CHECK (method IN ('when_bought', 'outside')),
    cost_code TEXT NOT NULL DEFAULT '',
    pay_code TEXT NOT NULL DEFAULT '',
    accountant TEXT NOT NULL DEFAULT '' CHECK (char_length(accountant) <= 120),
    starts_on DATE NOT NULL,
    set_by BIGINT REFERENCES users(id) ON DELETE SET NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT food_cost_methods_approved CHECK (method <> 'when_bought' OR (cost_code <> '' AND pay_code <> '' AND accountant <> ''))
);
CREATE INDEX IF NOT EXISTS food_cost_methods_latest ON food_cost_methods (workspace_id, id DESC);
