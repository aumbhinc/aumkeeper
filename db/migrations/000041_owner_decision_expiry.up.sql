ALTER TABLE owner_decisions ADD COLUMN expires_at TIMESTAMPTZ;
UPDATE owner_decisions SET expires_at = NOW() WHERE status = 'pending';
