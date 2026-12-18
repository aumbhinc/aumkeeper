-- The notice each business gets before pricing starts (#1086, a
-- prerequisite of ending early access, #1082). One row per attempt is the
-- delivery evidence: who it went to, the date it announced, when, and
-- whether the mail server accepted it. The partial unique index means a
-- business gets at most one successful notice, even if two staff press
-- send at once; a failed attempt stays on record and is retried.
CREATE TABLE IF NOT EXISTS pricing_notices (
    id           BIGSERIAL   PRIMARY KEY,
    workspace_id BIGINT      NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    recipient    TEXT        NOT NULL,
    effective_on DATE        NOT NULL,
    status       TEXT        NOT NULL CHECK (status IN ('sending', 'sent', 'failed')),
    error        TEXT        NOT NULL DEFAULT '',
    sent_by      TEXT        NOT NULL DEFAULT '',
    attempted_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS pricing_notices_one_success
    ON pricing_notices (workspace_id) WHERE status IN ('sending', 'sent');

CREATE INDEX IF NOT EXISTS pricing_notices_workspace ON pricing_notices (workspace_id, attempted_at);
