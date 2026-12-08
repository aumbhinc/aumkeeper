-- SSNs are stored encrypted (see internal/secure). The last four digits
-- are kept separately so pages can show "•••-••-1234" without decrypting.
-- Rows saved before encryption are encrypted by the app at startup.
ALTER TABLE staff ADD COLUMN IF NOT EXISTS ssn_last4 TEXT;
