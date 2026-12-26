-- One owner-controlled Business settings page (#1535, #1534). The tax name,
-- number, rate and whether prices include it stay in their workspaces
-- columns; this holds what those don't. No row means nothing was chosen, and
-- the business works exactly as before.
CREATE TABLE business_finance_settings (
    workspace_id BIGINT PRIMARY KEY REFERENCES workspaces(id) ON DELETE CASCADE,
    tax_registration TEXT NOT NULL DEFAULT 'unset' CHECK (tax_registration IN ('unset', 'registered', 'not_registered')),
    -- What a sale marked "no tax" does when prices include the tax: keep the
    -- shelf price, or take off the tax that was inside it.
    no_tax_price TEXT NOT NULL DEFAULT 'keep' CHECK (no_tax_price IN ('keep', 'reduce')),
    -- Not offered to owners until supplier bills record tax (#1538).
    purchase_tax TEXT NOT NULL DEFAULT 'unset' CHECK (purchase_tax IN ('unset', 'recoverable', 'in_cost')),
    -- The first day of the financial year. 29 February is not a start.
    year_start_month SMALLINT NOT NULL DEFAULT 1 CHECK (year_start_month BETWEEN 1 AND 12),
    year_start_day SMALLINT NOT NULL DEFAULT 1,
    -- When the settings as they stand were last confirmed, and by whom. The
    -- label stays if the person's account goes.
    confirmed_at TIMESTAMPTZ,
    confirmed_by BIGINT REFERENCES users(id) ON DELETE SET NULL,
    confirmed_label TEXT NOT NULL DEFAULT '',
    -- Goes up by one with every change, including the rate saved from New
    -- sale. A page showing an older version can't save.
    version INTEGER NOT NULL DEFAULT 0,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CONSTRAINT business_finance_year_start CHECK (year_start_day BETWEEN 1 AND
        CASE WHEN year_start_month = 2 THEN 28 WHEN year_start_month IN (4, 6, 9, 11) THEN 30 ELSE 31 END)
);

-- An owner can let a named admin change these settings. Owners always can.
ALTER TABLE workspace_members ADD COLUMN finance_settings BOOLEAN NOT NULL DEFAULT FALSE;

-- Every change to the settings, the tax columns of workspaces or the people
-- allowed, one row a field, written in the same transaction. Like
-- audit_events, the actor has no foreign key: the row never changes.
CREATE TABLE business_finance_changes (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    changed_at TIMESTAMPTZ NOT NULL DEFAULT clock_timestamp(),
    actor_user_id BIGINT NOT NULL,
    actor_label TEXT NOT NULL,
    actor_role TEXT NOT NULL,
    field TEXT NOT NULL,
    old_value TEXT NOT NULL,
    new_value TEXT NOT NULL
);
CREATE INDEX business_finance_changes_recent ON business_finance_changes (workspace_id, id DESC);

CREATE FUNCTION preserve_business_finance_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' AND current_setting('aumkeeper.delete_workspace', true) = OLD.workspace_id::text THEN
        RETURN OLD;
    END IF;
    RAISE EXCEPTION 'Business settings history is append-only';
END $$;
CREATE TRIGGER preserve_business_finance_change BEFORE UPDATE OR DELETE ON business_finance_changes
    FOR EACH ROW EXECUTE FUNCTION preserve_business_finance_change();
