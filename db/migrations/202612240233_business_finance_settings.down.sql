-- Drops the settings owners chose, who may change them, and the history.
-- The tax name, number, rate and whether prices include it are not here.
DROP TABLE IF EXISTS business_finance_changes;
DROP FUNCTION IF EXISTS preserve_business_finance_change();
ALTER TABLE workspace_members DROP COLUMN IF EXISTS finance_settings;
DROP TABLE IF EXISTS business_finance_settings;
