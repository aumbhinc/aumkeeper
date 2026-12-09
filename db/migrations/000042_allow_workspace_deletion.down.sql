-- Restore the guards from 000030 (no workspace-deletion exception).
CREATE OR REPLACE FUNCTION accounting_guard_journal() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE d NUMERIC; c NUMERIC; n BIGINT;
BEGIN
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

DROP TABLE IF EXISTS workspace_deletions;
