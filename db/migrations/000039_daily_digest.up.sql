-- Daily digest emails to owners and admins (#63).

-- What each person wants in their digest. No row means everything on.
CREATE TABLE IF NOT EXISTS digest_prefs (
    workspace_id BIGINT  NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    user_id      BIGINT  NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    tasks        BOOLEAN NOT NULL DEFAULT true,
    stock        BOOLEAN NOT NULL DEFAULT true,
    invoices     BOOLEAN NOT NULL DEFAULT true,
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (workspace_id, user_id)
);

-- One digest per person per day, even with several app machines.
CREATE TABLE IF NOT EXISTS digest_sends (
    workspace_id BIGINT      NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    user_id      BIGINT      NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    day          DATE        NOT NULL,
    sent_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (workspace_id, user_id, day)
);
