-- Private, unclaimed prospect workspaces (#868, parent #866).
-- A prospect workspace has no owner account (created_by IS NULL, no
-- workspace_members row), is created only by AumKeeper staff, and can never
-- go public or take orders. Enforced here in the database as well as in the
-- handlers.
ALTER TABLE workspaces ADD COLUMN unclaimed BOOLEAN NOT NULL DEFAULT false;
CREATE INDEX idx_workspaces_unclaimed ON workspaces(id) WHERE unclaimed;

-- Imported menu provenance. Historical prices are reference only: they are
-- never copied to products.price or products.online_price.
CREATE TABLE prospect_menu_items (
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    product_id BIGINT NOT NULL REFERENCES products(id) ON DELETE CASCADE,
    item_key TEXT NOT NULL,
    historical_price_cents BIGINT CHECK (historical_price_cents >= 0),
    source TEXT NOT NULL,
    PRIMARY KEY (workspace_id, item_key),
    UNIQUE (product_id)
);

-- Every admin action on a prospect workspace, with the admin's identity.
-- No foreign key: the trail outlives the workspace.
CREATE TABLE prospect_audit (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL,
    admin_email TEXT NOT NULL CHECK (admin_email <> ''),
    action TEXT NOT NULL,
    detail JSONB NOT NULL DEFAULT '{}',
    recorded_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX idx_prospect_audit_workspace ON prospect_audit(workspace_id, id);

CREATE FUNCTION is_unclaimed_workspace(ws BIGINT) RETURNS boolean
LANGUAGE sql STABLE AS $$ SELECT COALESCE((SELECT unclaimed FROM workspaces WHERE id = ws), false) $$;

CREATE FUNCTION forbid_unclaimed_public() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_TABLE_NAME = 'storefronts' THEN
        IF NEW.enabled AND is_unclaimed_workspace(NEW.workspace_id) THEN
            RAISE EXCEPTION 'An unclaimed workspace cannot have a public storefront' USING ERRCODE = '23514';
        END IF;
    ELSIF TG_TABLE_NAME = 'products' THEN
        IF NEW.online_published AND is_unclaimed_workspace(NEW.workspace_id) THEN
            RAISE EXCEPTION 'An unclaimed workspace cannot publish products' USING ERRCODE = '23514';
        END IF;
    ELSE
        IF is_unclaimed_workspace(NEW.workspace_id) THEN
            RAISE EXCEPTION 'An unclaimed workspace cannot take orders' USING ERRCODE = '23514';
        END IF;
    END IF;
    RETURN NEW;
END $$;

CREATE TRIGGER storefronts_no_unclaimed_public BEFORE INSERT OR UPDATE ON storefronts
    FOR EACH ROW EXECUTE FUNCTION forbid_unclaimed_public();
CREATE TRIGGER products_no_unclaimed_publish BEFORE INSERT OR UPDATE ON products
    FOR EACH ROW EXECUTE FUNCTION forbid_unclaimed_public();
CREATE TRIGGER orders_no_unclaimed BEFORE INSERT ON orders
    FOR EACH ROW EXECUTE FUNCTION forbid_unclaimed_public();
