-- A private link for one business's owner to confirm details and answer what
-- AumKeeper still needs to finish the store (#1569). Only the SHA-256 of the
-- link is kept. Answers are proposals: the live store changes only when the
-- signed-in owner applies them.
CREATE TABLE IF NOT EXISTS owner_questionnaires (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    token_hash BYTEA NOT NULL UNIQUE CHECK (length(token_hash) = 32),
    created_by_admin_email TEXT NOT NULL CHECK (created_by_admin_email <> ''),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    expires_at TIMESTAMPTZ NOT NULL,
    revoked_at TIMESTAMPTZ,
    opened_at TIMESTAMPTZ,
    answers JSONB NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(answers) = 'object' AND pg_column_size(answers) < 200000),
    revision INTEGER NOT NULL DEFAULT 0,
    submitted_at TIMESTAMPTZ,
    notice_tried_at TIMESTAMPTZ,
    notified_at TIMESTAMPTZ,
    applied_at TIMESTAMPTZ
);
-- One at a time for a business; a new link replaces the old one's.
CREATE UNIQUE INDEX IF NOT EXISTS owner_questionnaires_one_open ON owner_questionnaires (workspace_id) WHERE applied_at IS NULL;
CREATE INDEX IF NOT EXISTS owner_questionnaires_to_notify ON owner_questionnaires (submitted_at) WHERE submitted_at IS NOT NULL AND notified_at IS NULL;

CREATE TABLE IF NOT EXISTS owner_questionnaire_files (
    id BIGSERIAL PRIMARY KEY,
    questionnaire_id BIGINT NOT NULL REFERENCES owner_questionnaires(id) ON DELETE CASCADE,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    question TEXT NOT NULL CHECK (char_length(question) <= 40),
    content_type TEXT NOT NULL CHECK (content_type IN ('image/jpeg', 'image/png', 'image/webp', 'application/pdf')),
    data BYTEA NOT NULL CHECK (octet_length(data) BETWEEN 1 AND 10485760),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS owner_questionnaire_files_by ON owner_questionnaire_files (questionnaire_id, id);
CREATE INDEX IF NOT EXISTS owner_questionnaire_files_ws ON owner_questionnaire_files (workspace_id);
