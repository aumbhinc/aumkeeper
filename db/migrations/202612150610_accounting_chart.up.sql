-- Books 01 (#574): a chart of accounts an accountant can trace.
-- Accounts may have a parent in the same group (custom subaccounts), and
-- can be archived: an archived account keeps its history and balances but
-- takes no new postings (Post already requires active accounts). A used
-- account keeps its code, group and normal side, so historical reports
-- never change meaning; its name may change. Deleting a used account is
-- already refused by the accounting_lines foreign key.
ALTER TABLE accounting_accounts
    ADD COLUMN parent_id BIGINT,
    ADD COLUMN archived_at TIMESTAMPTZ,
    ADD CONSTRAINT accounting_accounts_parent_fk
        FOREIGN KEY (workspace_id, parent_id) REFERENCES accounting_accounts(workspace_id, id),
    ADD CONSTRAINT accounting_accounts_parent_other CHECK (parent_id IS DISTINCT FROM id);
CREATE INDEX accounting_accounts_parent_idx ON accounting_accounts(workspace_id, parent_id) WHERE parent_id IS NOT NULL;

CREATE OR REPLACE FUNCTION accounting_guard_account() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE pg SMALLINT; cur BIGINT; depth INT := 0;
BEGIN
 IF TG_OP = 'UPDATE' AND (NEW.code IS DISTINCT FROM OLD.code OR NEW.account_group IS DISTINCT FROM OLD.account_group
     OR NEW.normal_side IS DISTINCT FROM OLD.normal_side OR NEW.workspace_id IS DISTINCT FROM OLD.workspace_id)
   AND EXISTS (SELECT 1 FROM accounting_lines WHERE workspace_id = OLD.workspace_id AND account_id = OLD.id) THEN
  RAISE EXCEPTION 'A used account keeps its code, group and normal side' USING ERRCODE = 'ZK003';
 END IF;
 IF NEW.parent_id IS NOT NULL AND (TG_OP = 'INSERT' OR NEW.parent_id IS DISTINCT FROM OLD.parent_id
     OR NEW.account_group IS DISTINCT FROM OLD.account_group) THEN
  -- One chart change at a time per business, so two moves can't form a
  -- cycle between them.
  PERFORM pg_advisory_xact_lock(574, NEW.workspace_id::int);
  SELECT account_group INTO pg FROM accounting_accounts WHERE workspace_id = NEW.workspace_id AND id = NEW.parent_id;
  IF pg IS NULL THEN
   RAISE EXCEPTION 'Parent account not found in this business' USING ERRCODE = 'ZK002';
  END IF;
  IF pg <> NEW.account_group THEN
   RAISE EXCEPTION 'A parent account must be in the same group' USING ERRCODE = 'ZK002';
  END IF;
  cur := NEW.parent_id;
  WHILE cur IS NOT NULL LOOP
   IF cur = NEW.id THEN
    RAISE EXCEPTION 'Account parents would form a cycle' USING ERRCODE = 'ZK001';
   END IF;
   depth := depth + 1;
   IF depth > 8 THEN
    RAISE EXCEPTION 'Accounts nest at most 8 levels deep' USING ERRCODE = 'ZK001';
   END IF;
   SELECT parent_id INTO cur FROM accounting_accounts WHERE workspace_id = NEW.workspace_id AND id = cur;
  END LOOP;
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER accounting_account_guard BEFORE INSERT OR UPDATE ON accounting_accounts
    FOR EACH ROW EXECUTE FUNCTION accounting_guard_account();
