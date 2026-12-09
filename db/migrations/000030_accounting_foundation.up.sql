-- Additive foundation; legacy ledger remains authoritative until reconciled.
CREATE TABLE IF NOT EXISTS accounting_accounts (
 id BIGSERIAL PRIMARY KEY,
 workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
 code TEXT NOT NULL CHECK (length(trim(code)) > 0),
 name TEXT NOT NULL CHECK (length(trim(name)) > 0),
 account_group SMALLINT NOT NULL CHECK (account_group BETWEEN 1 AND 8),
 normal_side TEXT NOT NULL CHECK (normal_side IN ('debit','credit')),
 active BOOLEAN NOT NULL DEFAULT TRUE,
 UNIQUE (workspace_id, code), UNIQUE (workspace_id,id)
);
CREATE TABLE IF NOT EXISTS accounting_journals (
 id BIGSERIAL PRIMARY KEY,
 workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
 entry_date DATE NOT NULL,
 source_key TEXT NOT NULL CHECK (length(trim(source_key)) > 0),
 description TEXT NOT NULL DEFAULT '',
 posted BOOLEAN NOT NULL DEFAULT FALSE,
 created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
 UNIQUE (workspace_id,source_key), UNIQUE (workspace_id,id)
);
CREATE TABLE IF NOT EXISTS accounting_lines (
 id BIGSERIAL PRIMARY KEY,
 workspace_id BIGINT NOT NULL,
 journal_id BIGINT NOT NULL,
 account_id BIGINT NOT NULL,
 debit_cents BIGINT NOT NULL DEFAULT 0,
 credit_cents BIGINT NOT NULL DEFAULT 0,
 CHECK ((debit_cents > 0 AND credit_cents = 0) OR (credit_cents > 0 AND debit_cents = 0)),
 FOREIGN KEY (workspace_id,journal_id) REFERENCES accounting_journals(workspace_id,id),
 FOREIGN KEY (workspace_id,account_id) REFERENCES accounting_accounts(workspace_id,id)
);
CREATE INDEX IF NOT EXISTS accounting_lines_journal_idx ON accounting_lines(workspace_id,journal_id);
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
DROP TRIGGER IF EXISTS accounting_journal_guard ON accounting_journals;
CREATE TRIGGER accounting_journal_guard BEFORE INSERT OR UPDATE OR DELETE ON accounting_journals FOR EACH ROW EXECUTE FUNCTION accounting_guard_journal();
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
DROP TRIGGER IF EXISTS accounting_line_guard ON accounting_lines;
CREATE TRIGGER accounting_line_guard BEFORE INSERT OR UPDATE OR DELETE ON accounting_lines FOR EACH ROW EXECUTE FUNCTION accounting_guard_line();
