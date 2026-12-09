-- A published name may go offline or change, but its address must never
-- start serving a different business. Keep the name after workspace deletion.
CREATE TABLE IF NOT EXISTS storefront_slug_claims (
    slug TEXT PRIMARY KEY,
    workspace_id BIGINT REFERENCES workspaces(id) ON DELETE SET NULL
);

CREATE OR REPLACE FUNCTION claim_storefront_slug() RETURNS TRIGGER
LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO storefront_slug_claims AS claim (slug, workspace_id)
    VALUES (NEW.slug, NEW.workspace_id)
    ON CONFLICT (slug) DO UPDATE SET workspace_id = EXCLUDED.workspace_id
    WHERE claim.workspace_id = EXCLUDED.workspace_id;

    IF NOT FOUND THEN
        RAISE EXCEPTION 'Storefront URL identifier is already reserved'
            USING ERRCODE = '23505', CONSTRAINT = 'storefront_slug_claims_pkey';
    END IF;
    RETURN NEW;
END;
$$;

CREATE OR REPLACE TRIGGER claim_storefront_slug
    AFTER INSERT OR UPDATE OF slug, workspace_id ON storefronts
    FOR EACH ROW EXECUTE FUNCTION claim_storefront_slug();

INSERT INTO storefront_slug_claims (slug, workspace_id)
SELECT slug, workspace_id FROM storefronts
ON CONFLICT (slug) DO NOTHING;
