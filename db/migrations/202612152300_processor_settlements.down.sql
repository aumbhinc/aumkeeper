DROP TRIGGER IF EXISTS accounting_journal_period ON accounting_journals;
DROP FUNCTION IF EXISTS accounting_guard_period();
DROP TABLE IF EXISTS accounting_period_closes;
DROP TABLE IF EXISTS bank_deposit_matches;
DROP TABLE IF EXISTS processor_settlements;
DROP FUNCTION IF EXISTS settlement_guard();
