-- What a business calls the tax on its sales, and its tax registration
-- number (#1339). '' means the usual name in its country ("Sales tax" in the
-- US, "VAT" in Nepal; internal/currency) and no number, so every existing
-- business reads exactly as before. The rate stays in sales_tax_rate.
ALTER TABLE workspaces ADD COLUMN tax_name TEXT NOT NULL DEFAULT ''
    CONSTRAINT workspaces_tax_name_length CHECK (char_length(tax_name) <= 30);
ALTER TABLE workspaces ADD COLUMN tax_number TEXT NOT NULL DEFAULT ''
    CONSTRAINT workspaces_tax_number_length CHECK (char_length(tax_number) <= 40);
