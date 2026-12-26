-- Drops the tax names and registration numbers owners entered.
ALTER TABLE workspaces DROP COLUMN IF EXISTS tax_number;
ALTER TABLE workspaces DROP COLUMN IF EXISTS tax_name;
