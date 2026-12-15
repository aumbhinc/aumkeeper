-- Back to hashing the lower-cased, trimmed address only. Hashes the up file
-- recomputed are put back to the plain hash of the owner's address where
-- that hash is free; a grant is never removed or moved.
WITH changed AS (
    SELECT g.id, g.created_at,
           entitlement_email_hash_exact(u.email) AS old_hash
    FROM entitlement_grants g
    JOIN users u ON u.id = g.owner_user_id
    WHERE g.owner_email_hash = entitlement_email_hash(u.email)
      AND g.owner_email_hash <> entitlement_email_hash_exact(u.email)
), ranked AS (
    SELECT id, old_hash,
           row_number() OVER (PARTITION BY old_hash ORDER BY created_at, id) AS rn
    FROM changed
)
UPDATE entitlement_grants g
SET owner_email_hash = r.old_hash
FROM ranked r
WHERE g.id = r.id
  AND r.rn = 1
  AND NOT EXISTS (
      SELECT 1 FROM entitlement_grants o
      WHERE o.kind = g.kind AND o.owner_email_hash = r.old_hash
  );

CREATE OR REPLACE FUNCTION grant_intelligent_intro() RETURNS trigger
    LANGUAGE plpgsql AS
$$
BEGIN
    INSERT INTO entitlement_grants (workspace_id, kind, owner_user_id, owner_email_hash, starts_at, ends_at)
    SELECT NEW.id, 'intelligent_intro', NEW.created_by,
           (SELECT entitlement_email_hash(u.email) FROM users u WHERE u.id = NEW.created_by),
           NEW.created_at, intelligent_intro_ends(NEW.created_at)
    ON CONFLICT DO NOTHING;
    RETURN NEW;
END
$$;

CREATE OR REPLACE FUNCTION entitlement_email_hash(email TEXT) RETURNS TEXT
    LANGUAGE sql IMMUTABLE AS
$$ SELECT encode(sha256(convert_to(lower(btrim(email)), 'UTF8')), 'hex') $$;

DROP FUNCTION IF EXISTS entitlement_email_hash_exact(TEXT);
DROP FUNCTION IF EXISTS entitlement_email_normalise(TEXT);
