-- Processor settlements and bank deposit matching (#546), with a journal
-- guard on the books' lock date from #846.
--
-- A settlement is the processor's statement for one batch: sales it
-- settled, refunds it netted, its fee and the net it will pay out. It
-- posts one journal (clearing -> in transit, fee expense) and never
-- touches revenue. A match ties a bank deposit to a settlement, whole or
-- in part, and posts a second journal (in transit -> bank); a deposit that
-- covers several settlements is recorded once with its total. All are
-- immutable and deleted only with their business; a wrong match is
-- reversed by a journal, not edited or deleted away.
CREATE TABLE processor_settlements (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    provider TEXT NOT NULL CHECK (provider ~ '^[a-z0-9_-]{1,40}$'),
    reference TEXT NOT NULL CHECK (reference ~ '^[A-Za-z0-9._-]{1,80}$'),
    settled_on DATE NOT NULL,
    gross_cents BIGINT NOT NULL CHECK (gross_cents > 0),
    refund_cents BIGINT NOT NULL DEFAULT 0 CHECK (refund_cents >= 0),
    fee_cents BIGINT NOT NULL DEFAULT 0 CHECK (fee_cents >= 0),
    net_cents BIGINT NOT NULL CHECK (net_cents > 0),
    journal_id BIGINT NOT NULL,
    -- The user who imported it. No foreign key: removing a user must not
    -- touch an accounting record (as accounting_journals.posted_by).
    imported_by BIGINT NOT NULL CHECK (imported_by > 0),
    imported_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (workspace_id, provider, reference),
    UNIQUE (workspace_id, id),
    CHECK (net_cents = gross_cents - refund_cents - fee_cents),
    FOREIGN KEY (workspace_id, journal_id) REFERENCES accounting_journals(workspace_id, id)
);

-- One bank deposit, as the bank statement shows it, recorded once per bank
-- account and reference. Its matches across all settlements can never add
-- up to more than its total, so one deposit cannot be counted twice.
CREATE TABLE bank_deposits (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    bank_code TEXT NOT NULL CHECK (bank_code IN ('1110', '1120')),
    deposit_ref TEXT NOT NULL CHECK (deposit_ref ~ '^[A-Za-z0-9._-]{1,80}$'),
    deposited_on DATE NOT NULL,
    total_cents BIGINT NOT NULL CHECK (total_cents > 0),
    recorded_by BIGINT NOT NULL CHECK (recorded_by > 0),
    recorded_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (workspace_id, bank_code, deposit_ref),
    UNIQUE (workspace_id, id)
);

CREATE TABLE bank_deposit_matches (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    settlement_id BIGINT NOT NULL,
    deposit_id BIGINT NOT NULL,
    -- The bank's own reference, kept exactly as given.
    deposit_ref TEXT NOT NULL CHECK (deposit_ref ~ '^[A-Za-z0-9._-]{1,80}$'),
    deposited_on DATE NOT NULL,
    cents BIGINT NOT NULL CHECK (cents > 0),
    bank_code TEXT NOT NULL CHECK (bank_code IN ('1110', '1120')),
    -- A person picked this match by hand rather than accepting a suggestion;
    -- the reason is then required.
    manual BOOLEAN NOT NULL DEFAULT FALSE,
    reason TEXT NOT NULL DEFAULT '' CHECK (char_length(reason) <= 500),
    journal_id BIGINT NOT NULL,
    matched_by BIGINT NOT NULL CHECK (matched_by > 0),
    matched_email TEXT NOT NULL DEFAULT '',
    matched_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    reversed_on DATE,
    reversed_by BIGINT CHECK (reversed_by > 0),
    reverse_reason TEXT NOT NULL DEFAULT '' CHECK (char_length(reverse_reason) <= 500),
    reversal_journal_id BIGINT,
    UNIQUE (workspace_id, settlement_id, deposit_ref),
    UNIQUE (workspace_id, id),
    CHECK (NOT manual OR char_length(btrim(reason)) > 0),
    CHECK ((reversed_on IS NULL) = (reversal_journal_id IS NULL)),
    FOREIGN KEY (workspace_id, settlement_id) REFERENCES processor_settlements(workspace_id, id) ON DELETE CASCADE,
    FOREIGN KEY (workspace_id, deposit_id) REFERENCES bank_deposits(workspace_id, id) ON DELETE CASCADE,
    FOREIGN KEY (workspace_id, journal_id) REFERENCES accounting_journals(workspace_id, id),
    FOREIGN KEY (workspace_id, reversal_journal_id) REFERENCES accounting_journals(workspace_id, id)
);
CREATE INDEX bank_deposit_matches_settlement ON bank_deposit_matches(workspace_id, settlement_id);
CREATE INDEX bank_deposit_matches_deposit ON bank_deposit_matches(workspace_id, deposit_id);

-- Defence in depth for MatchDeposit: a match carries its deposit's bank,
-- reference and date, and the deposit's live matches never exceed its total.
CREATE OR REPLACE FUNCTION bank_deposit_match_fits() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE d bank_deposits%ROWTYPE; used BIGINT;
BEGIN
    SELECT * INTO d FROM bank_deposits WHERE workspace_id = NEW.workspace_id AND id = NEW.deposit_id FOR UPDATE;
    IF d.bank_code <> NEW.bank_code OR d.deposit_ref <> NEW.deposit_ref OR d.deposited_on <> NEW.deposited_on THEN
        RAISE EXCEPTION 'a deposit match must carry its deposit''s bank, reference and date' USING ERRCODE = 'check_violation';
    END IF;
    SELECT COALESCE(SUM(cents), 0) INTO used FROM bank_deposit_matches
    WHERE workspace_id = NEW.workspace_id AND deposit_id = NEW.deposit_id AND reversed_on IS NULL;
    IF used + NEW.cents > d.total_cents THEN
        RAISE EXCEPTION 'matches total more than the deposit (% + % > %)', used, NEW.cents, d.total_cents USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END $$;
CREATE TRIGGER bank_deposit_matches_fit BEFORE INSERT ON bank_deposit_matches
    FOR EACH ROW EXECUTE FUNCTION bank_deposit_match_fits();

CREATE OR REPLACE FUNCTION settlement_guard() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    -- Rows leave only with their business (DeleteWorkspace sets
    -- aumkeeper.delete_workspace, as for posted journals in 000042). A
    -- deleted match would free its cents to be matched again while its
    -- journal stays posted, so the bank would be counted twice.
    IF TG_OP = 'DELETE' THEN
        IF current_setting('aumkeeper.delete_workspace', true) = OLD.workspace_id::text THEN
            RETURN OLD;
        END IF;
        RAISE EXCEPTION 'Settlement records are deleted only with their business';
    END IF;
    IF TG_TABLE_NAME = 'processor_settlements' THEN
        RAISE EXCEPTION 'A settlement is immutable';
    END IF;
    IF TG_TABLE_NAME = 'bank_deposits' THEN
        RAISE EXCEPTION 'A recorded bank deposit is immutable';
    END IF;
    -- A match changes once: it is reversed. Nothing else may change.
    IF OLD.reversed_on IS NOT NULL
       OR NEW.id <> OLD.id OR NEW.workspace_id <> OLD.workspace_id OR NEW.settlement_id <> OLD.settlement_id
       OR NEW.deposit_id <> OLD.deposit_id
       OR NEW.deposit_ref <> OLD.deposit_ref OR NEW.deposited_on <> OLD.deposited_on OR NEW.cents <> OLD.cents
       OR NEW.bank_code <> OLD.bank_code OR NEW.manual <> OLD.manual OR NEW.reason <> OLD.reason
       OR NEW.journal_id <> OLD.journal_id OR NEW.matched_by <> OLD.matched_by THEN
        RAISE EXCEPTION 'A bank deposit match can only be reversed, once';
    END IF;
    RETURN NEW;
END $$;
CREATE TRIGGER processor_settlements_immutable BEFORE UPDATE OR DELETE ON processor_settlements
    FOR EACH ROW EXECUTE FUNCTION settlement_guard();
CREATE TRIGGER bank_deposits_immutable BEFORE UPDATE OR DELETE ON bank_deposits
    FOR EACH ROW EXECUTE FUNCTION settlement_guard();
CREATE TRIGGER bank_deposit_matches_reverse_only BEFORE UPDATE OR DELETE ON bank_deposit_matches
    FOR EACH ROW EXECUTE FUNCTION settlement_guard();

-- Defence in depth for the books' lock date (#846, accounting_period_locks).
-- accounting.PostEntry refuses a journal dated on or before closed_through
-- with ErrPeriodClosed before it posts. This guard refuses the same date
-- for any writer that skips PostEntry. It fires when a journal is posted
-- (posted turns true; a journal is never inserted posted), so a replay,
-- which inserts nothing, is never refused, and PostEntry's own typed error
-- still reaches its callers.
CREATE OR REPLACE FUNCTION accounting_guard_period() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE closed DATE;
BEGIN
    SELECT closed_through INTO closed FROM accounting_period_locks WHERE workspace_id = NEW.workspace_id;
    IF closed IS NOT NULL AND NEW.entry_date <= closed THEN
        RAISE EXCEPTION 'accounting period closed through %', closed USING ERRCODE = 'check_violation';
    END IF;
    RETURN NEW;
END $$;
CREATE TRIGGER accounting_journal_period BEFORE UPDATE OF posted ON accounting_journals
    FOR EACH ROW WHEN (NEW.posted AND NOT OLD.posted) EXECUTE FUNCTION accounting_guard_period();
