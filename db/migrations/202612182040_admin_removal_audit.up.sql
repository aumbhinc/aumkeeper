-- Operation Clean Slate (#1048, #1116): every look at, refusal of and removal
-- of a business through the platform-admin removal page.
--
-- No foreign key to workspaces or users: the record must outlive the business
-- it describes, like workspace_deletions and prospect_audit. It holds the
-- business id and name, the admin, the reasons a removal was refused, and the
-- business's record counts at that moment. No customer, staff or financial
-- detail beyond counts.
--
-- Append-only: rows can't be changed or deleted.
CREATE TABLE admin_removal_audit (
    id            BIGSERIAL   PRIMARY KEY,
    at            TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    action        TEXT        NOT NULL CHECK (action IN ('preview', 'refused', 'removed')),
    workspace_id  BIGINT      NOT NULL,
    business_name TEXT        NOT NULL DEFAULT '',
    admin_user_id BIGINT,
    admin_email   TEXT        NOT NULL DEFAULT '',
    reasons       TEXT[]      NOT NULL DEFAULT '{}',
    counts        JSONB       NOT NULL DEFAULT '{}'
);
CREATE INDEX admin_removal_audit_workspace ON admin_removal_audit (workspace_id, at);

CREATE FUNCTION admin_removal_audit_append_only() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'admin_removal_audit is append-only';
END $$;

CREATE TRIGGER admin_removal_audit_append_only
    BEFORE UPDATE OR DELETE ON admin_removal_audit
    FOR EACH ROW EXECUTE FUNCTION admin_removal_audit_append_only();
