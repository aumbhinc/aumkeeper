-- Operation Aum Identity WP-03 (#1166): an optional age check at the door
-- of the online store. NULL (the default) means none. With 18 or 21, the
-- store's pages first ask visitors to confirm they are that age. It is a
-- self-declaration, labeled as such, never a substitute for checking ID.
ALTER TABLE storefronts ADD COLUMN IF NOT EXISTS age_gate SMALLINT;
ALTER TABLE storefronts ADD CONSTRAINT storefronts_age_gate_range
    CHECK (age_gate IS NULL OR age_gate BETWEEN 18 AND 21);
