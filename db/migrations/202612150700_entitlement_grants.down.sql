DROP TRIGGER IF EXISTS workspaces_intelligent_intro ON workspaces;
DROP FUNCTION IF EXISTS grant_intelligent_intro();
DROP FUNCTION IF EXISTS entitlement_email_hash(TEXT);
DROP FUNCTION IF EXISTS intelligent_intro_ends(TIMESTAMPTZ);
DROP TABLE IF EXISTS entitlement_grants;
