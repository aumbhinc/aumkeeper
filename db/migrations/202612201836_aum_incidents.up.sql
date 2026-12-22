-- Aum AI incidents (#1201, #1199): verified friction found in a business's
-- own records, deduplicated by fingerprint, with the founder's Action
-- Required inbox state and outcome verification.
--
-- Privacy: an incident holds the workspace id, a code and counts only. No
-- names, emails, phone numbers, order contents or free text from customers.
-- Summary, next action and the GitHub issue draft are built from the code.
CREATE TABLE aum_incidents (
    id                 BIGSERIAL   PRIMARY KEY,
    workspace_id       BIGINT      NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    code               TEXT        NOT NULL,
    severity           TEXT        NOT NULL CHECK (severity IN ('critical', 'high', 'routine')),
    owner_kind         TEXT        NOT NULL CHECK (owner_kind IN ('engineering', 'founder', 'customer')),
    evidence           JSONB       NOT NULL DEFAULT '{}'::jsonb,
    status             TEXT        NOT NULL DEFAULT 'open'
                                   CHECK (status IN ('open', 'acknowledged', 'resolved')),
    detected_at        TIMESTAMPTZ NOT NULL,
    last_seen_at       TIMESTAMPTZ NOT NULL,
    checkpoints        INT         NOT NULL DEFAULT 0,
    last_checkpoint_at TIMESTAMPTZ,
    acknowledged_at    TIMESTAMPTZ,
    acknowledged_by    BIGINT      REFERENCES users(id) ON DELETE SET NULL,
    resolved_at        TIMESTAMPTZ,
    resolution         TEXT        CHECK (resolution IN ('verified_cleared', 'founder_closed')),
    issue_url          TEXT,
    -- A founder exception holds while the problem persists, so the next run
    -- does not reopen it; it is lifted once a run no longer finds it.
    exception_held     BOOLEAN     NOT NULL DEFAULT false,
    CHECK ((status = 'resolved') = (resolved_at IS NOT NULL)),
    CHECK (NOT exception_held OR resolution = 'founder_closed')
);

-- One unresolved incident per business and problem; a problem that comes
-- back after it was resolved opens a new incident (counted as recurrence).
CREATE UNIQUE INDEX aum_incidents_one_open
    ON aum_incidents (workspace_id, code) WHERE status <> 'resolved';
-- At most one held exception per business and problem.
CREATE UNIQUE INDEX aum_incidents_one_held
    ON aum_incidents (workspace_id, code) WHERE exception_held;
CREATE INDEX aum_incidents_inbox ON aum_incidents (status, severity, detected_at);
