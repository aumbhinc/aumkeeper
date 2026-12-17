-- AI spending caps (#905). Every model call is reserved here before it is
-- sent and settled after it (internal/aispend). workspace_id NULL is the
-- public website helper.
CREATE TABLE ai_spend_events (
    id                  BIGSERIAL PRIMARY KEY,
    workspace_id        INTEGER REFERENCES workspaces(id) ON DELETE CASCADE,
    feature             TEXT NOT NULL CHECK (char_length(feature) BETWEEN 1 AND 40),
    model               TEXT NOT NULL DEFAULT '' CHECK (char_length(model) <= 80),
    status              TEXT NOT NULL CHECK (status IN ('reserved', 'settled', 'released')),
    reserved_millicents BIGINT NOT NULL CHECK (reserved_millicents >= 0),
    cost_millicents     BIGINT NOT NULL DEFAULT 0 CHECK (cost_millicents >= 0),
    input_tokens        BIGINT NOT NULL DEFAULT 0 CHECK (input_tokens >= 0),
    output_tokens       BIGINT NOT NULL DEFAULT 0 CHECK (output_tokens >= 0),
    created_at          TIMESTAMPTZ NOT NULL DEFAULT now(),
    settled_at          TIMESTAMPTZ
);
CREATE INDEX ai_spend_events_workspace_created ON ai_spend_events (workspace_id, created_at);
CREATE INDEX ai_spend_events_created ON ai_spend_events (created_at);

-- An owner's own monthly cap, which can only lower the plan's.
CREATE TABLE ai_spend_limits (
    workspace_id      INTEGER PRIMARY KEY REFERENCES workspaces(id) ON DELETE CASCADE,
    monthly_cap_cents BIGINT NOT NULL CHECK (monthly_cap_cents >= 0),
    updated_by        INTEGER REFERENCES users(id) ON DELETE SET NULL,
    updated_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);
