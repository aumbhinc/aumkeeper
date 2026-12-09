-- Trial emails sent to each business (#205). The primary key makes each
-- kind go out at most once, even with several app machines.
CREATE TABLE IF NOT EXISTS trial_emails (
    workspace_id BIGINT      NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    kind         TEXT        NOT NULL CHECK (kind IN ('trial_ending', 'trial_ended')),
    sent_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (workspace_id, kind)
);
