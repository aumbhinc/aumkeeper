DROP TRIGGER IF EXISTS accounting_account_guard ON accounting_accounts;
DROP FUNCTION IF EXISTS accounting_guard_account();
DROP INDEX IF EXISTS accounting_accounts_parent_idx;
ALTER TABLE accounting_accounts
    DROP CONSTRAINT IF EXISTS accounting_accounts_parent_other,
    DROP CONSTRAINT IF EXISTS accounting_accounts_parent_fk,
    DROP COLUMN IF EXISTS archived_at,
    DROP COLUMN IF EXISTS parent_id;
