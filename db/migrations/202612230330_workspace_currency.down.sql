-- Without these columns every amount reads as US dollars again, so this
-- refuses to run while any business uses another currency.
DO $$ BEGIN
    IF EXISTS (SELECT 1 FROM workspaces WHERE currency <> 'USD') THEN
        RAISE EXCEPTION 'A business uses a currency other than USD; dropping the column would relabel its amounts';
    END IF;
END $$;
DROP TRIGGER IF EXISTS workspaces_currency_locked ON workspaces;
DROP FUNCTION IF EXISTS lock_workspace_currency();
DROP FUNCTION IF EXISTS workspace_has_amounts(BIGINT);
ALTER TABLE workspaces DROP COLUMN IF EXISTS currency;
ALTER TABLE workspaces DROP COLUMN IF EXISTS country;
