ALTER TABLE owner_decisions ADD COLUMN IF NOT EXISTS expires_at TIMESTAMPTZ;
UPDATE owner_decisions SET expires_at = NOW() WHERE status = 'pending';
