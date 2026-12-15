-- One complimentary month per mailbox, not per spelling (#730, row 3).
-- Before the one-grant-per-email check hashes an address, it is normalised:
-- lower-cased and trimmed, any "+tag" removed from the part before the @
-- (every domain), and dots removed from that part for gmail.com and
-- googlemail.com only (googlemail.com counts as gmail.com). So
-- Jane.Doe+shop@googlemail.com and janedoe@gmail.com are one mailbox.
-- Dots stay significant elsewhere, where they name different mailboxes.
CREATE OR REPLACE FUNCTION entitlement_email_normalise(email TEXT) RETURNS TEXT
    LANGUAGE sql IMMUTABLE AS
$$
SELECT CASE
    WHEN s.dom IS NULL OR s.loc = '' THEN s.e
    WHEN s.dom IN ('gmail.com', 'googlemail.com') THEN
        COALESCE(NULLIF(replace(split_part(s.loc, '+', 1), '.', ''), ''), s.loc) || '@gmail.com'
    ELSE COALESCE(NULLIF(split_part(s.loc, '+', 1), ''), s.loc) || '@' || s.dom
END
FROM (
    SELECT t.e,
           substring(t.e FROM '@([^@]*)$') AS dom,
           regexp_replace(t.e, '@[^@]*$', '') AS loc
    FROM (SELECT lower(btrim(email)) AS e) t
) s
$$;

-- The only place the hash is computed. grant_intelligent_intro() (the
-- trigger on workspaces) and this migration both call it, so a new
-- registration is checked against the normalised hash with no app change.
CREATE OR REPLACE FUNCTION entitlement_email_hash(email TEXT) RETURNS TEXT
    LANGUAGE sql IMMUTABLE AS
$$ SELECT encode(sha256(convert_to(entitlement_email_normalise(email), 'UTF8')), 'hex') $$;

-- The hash this table used before this migration: the lower-cased, trimmed
-- address as written. Grants made earlier, and grants whose account was
-- later deleted, still carry it.
CREATE OR REPLACE FUNCTION entitlement_email_hash_exact(email TEXT) RETURNS TEXT
    LANGUAGE sql IMMUTABLE AS
$$ SELECT encode(sha256(convert_to(lower(btrim(email)), 'UTF8')), 'hex') $$;

-- Same trigger as before, plus one more refusal: an address whose exact
-- spelling already holds a grant under the old hash gets none, so nobody who
-- was turned away before is let in by the change (this is what keeps a
-- deleted account's tagged address covered, since its hash cannot be
-- recomputed). Registration still succeeds; the workspace starts on Free.
CREATE OR REPLACE FUNCTION grant_intelligent_intro() RETURNS trigger
    LANGUAGE plpgsql AS
$$
BEGIN
    INSERT INTO entitlement_grants (workspace_id, kind, owner_user_id, owner_email_hash, starts_at, ends_at)
    SELECT NEW.id, 'intelligent_intro', NEW.created_by,
           (SELECT entitlement_email_hash(u.email) FROM users u WHERE u.id = NEW.created_by),
           NEW.created_at, intelligent_intro_ends(NEW.created_at)
    WHERE NOT EXISTS (
        SELECT 1
        FROM users u
        JOIN entitlement_grants g ON g.owner_email_hash = entitlement_email_hash_exact(u.email)
        WHERE u.id = NEW.created_by AND g.kind = 'intelligent_intro'
    )
    ON CONFLICT DO NOTHING;
    RETURN NEW;
END
$$;

-- Existing grants keep their workspace, owner and dates: nothing is
-- revoked, moved or duplicated. Only owner_email_hash is recomputed, and
-- only where it can be shown to come from the owner's current address (the
-- stored hash equals the exact-spelling hash of users.email). It is skipped, and
-- the old hash stays, where
--   * the account was deleted (owner_user_id is NULL): the address is gone,
--     so the old hash stays. For an address with no "+tag" and no gmail dots
--     it already equals the new hash. For the rest, the new trigger still
--     refuses that exact spelling (entitlement_email_hash_exact), but an
--     alias of it can get a month, because the original cannot be recovered;
--   * the hash no longer matches the user's address (the email was changed);
--   * the new hash is already held by another grant, or two grants would
--     get the same new hash (aliases that each already got a month): the
--     oldest takes it and the rest keep their old hash. Any alias of that
--     mailbox still normalises to the held hash, so it stays blocked.
WITH changed AS (
    SELECT g.id, g.created_at, entitlement_email_hash(u.email) AS new_hash
    FROM entitlement_grants g
    JOIN users u ON u.id = g.owner_user_id
    WHERE g.owner_email_hash = entitlement_email_hash_exact(u.email)
      AND g.owner_email_hash <> entitlement_email_hash(u.email)
), ranked AS (
    SELECT id, new_hash,
           row_number() OVER (PARTITION BY new_hash ORDER BY created_at, id) AS rn
    FROM changed
)
UPDATE entitlement_grants g
SET owner_email_hash = r.new_hash
FROM ranked r
WHERE g.id = r.id
  AND r.rn = 1
  AND NOT EXISTS (
      SELECT 1 FROM entitlement_grants o
      WHERE o.kind = g.kind AND o.owner_email_hash = r.new_hash
  );
