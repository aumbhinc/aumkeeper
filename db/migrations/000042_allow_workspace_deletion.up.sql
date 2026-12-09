-- Let an owner delete their whole business (#62). Posted journals and
-- their lines stay immutable, except inside a transaction that has set
-- aumkeeper.delete_workspace to that workspace's id with SET LOCAL, and
-- only for rows of that workspace. Nothing else sets it.
CREATE OR REPLACE FUNCTION accounting_guard_journal() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE d NUMERIC; c NUMERIC; n BIGINT;
BEGIN
 IF TG_OP = 'DELETE' AND current_setting('aumkeeper.delete_workspace', true) = OLD.workspace_id::text THEN
  RETURN OLD;
 END IF;
 IF TG_OP = 'INSERT' THEN
  IF NEW.posted THEN RAISE EXCEPTION 'Create journal before posting'; END IF;
  RETURN NEW;
 END IF;
 IF OLD.posted THEN RAISE EXCEPTION 'Posted journal is immutable'; END IF;
 IF TG_OP = 'DELETE' THEN RETURN OLD; END IF;
 IF NEW.posted THEN
  SELECT count(*),sum(debit_cents),sum(credit_cents) INTO n,d,c FROM accounting_lines WHERE workspace_id=OLD.workspace_id AND journal_id=OLD.id;
  IF n < 2 OR d IS DISTINCT FROM c OR d <= 0 THEN RAISE EXCEPTION 'Unbalanced journal'; END IF;
  IF NEW.id <> OLD.id OR NEW.workspace_id <> OLD.workspace_id THEN RAISE EXCEPTION 'Journal identity cannot change'; END IF;
 END IF;
 RETURN NEW;
END $$;

CREATE OR REPLACE FUNCTION accounting_guard_line() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE p BOOLEAN;
BEGIN
 IF TG_OP = 'DELETE' AND current_setting('aumkeeper.delete_workspace', true) = OLD.workspace_id::text THEN
  RETURN OLD;
 END IF;
 IF TG_OP <> 'INSERT' THEN
  SELECT posted INTO p FROM accounting_journals WHERE workspace_id=OLD.workspace_id AND id=OLD.journal_id FOR UPDATE;
  IF p THEN RAISE EXCEPTION 'Posted journal lines are immutable'; END IF;
 END IF;
 IF TG_OP <> 'DELETE' THEN
  SELECT posted INTO p FROM accounting_journals WHERE workspace_id=NEW.workspace_id AND id=NEW.journal_id FOR UPDATE;
  IF p THEN RAISE EXCEPTION 'Posted journal lines are immutable'; END IF;
  RETURN NEW;
 END IF;
 RETURN OLD;
END $$;

-- Record of deleted businesses: enough to answer "was it deleted, when,
-- by whom", with none of the business's data.
CREATE TABLE IF NOT EXISTS workspace_deletions (
    id           BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT      NOT NULL,
    deleted_by   TEXT        NOT NULL DEFAULT '',
    deleted_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
