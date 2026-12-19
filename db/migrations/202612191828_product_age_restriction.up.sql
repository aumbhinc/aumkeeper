-- Operation Aum Identity WP-01 (#1164, #1163): age-restricted products.
--
-- min_age is the minimum customer age for a product (tobacco, vapor,
-- alcohol); NULL means unrestricted. Every existing row stays NULL, so the
-- release before this one is unaffected.
--
-- Restricted products are kept off the online store by the database itself,
-- whatever the code does, until online verification and a founder-controlled
-- switch exist (#1171). Relaxing this constraint is a deliberate, reviewed
-- migration, never a code path.
ALTER TABLE products ADD COLUMN IF NOT EXISTS min_age SMALLINT;

ALTER TABLE products ADD CONSTRAINT products_min_age_range
    CHECK (min_age IS NULL OR min_age BETWEEN 18 AND 21);

ALTER TABLE products ADD CONSTRAINT products_age_restricted_offline
    CHECK (min_age IS NULL OR NOT online_published);
