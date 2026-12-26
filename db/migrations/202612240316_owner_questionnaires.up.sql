-- Owner questionnaires (#1570): one private link on which a business's owner
-- confirms or corrects what AumKeeper has, without signing in. The link's
-- key is never stored, only its SHA-256. Nothing here changes the store:
-- the signed-in owner applies answers one by one.
CREATE TABLE owner_questionnaires (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    template TEXT NOT NULL CHECK (template <> ''),
    token_hash BYTEA NOT NULL UNIQUE CHECK (length(token_hash) = 32),
    created_by_admin_email TEXT NOT NULL CHECK (created_by_admin_email <> ''),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    expires_at TIMESTAMPTZ NOT NULL,
    revoked_at TIMESTAMPTZ,
    started_at TIMESTAMPTZ,
    -- Who sent the answers, by their own word, and the text they agreed to.
    submitted_at TIMESTAMPTZ,
    submitted_name TEXT NOT NULL DEFAULT '' CHECK (char_length(submitted_name) <= 120),
    consent_text TEXT NOT NULL DEFAULT '',
    -- When to email the team that answers came in (NULL: nothing to send),
    -- and when that last worked.
    notice_due_at TIMESTAMPTZ,
    notice_sent_at TIMESTAMPTZ,
    CHECK (submitted_at IS NULL OR (submitted_name <> '' AND consent_text <> '')),
    UNIQUE (id, workspace_id)
);
CREATE UNIQUE INDEX owner_questionnaires_one ON owner_questionnaires (workspace_id);
CREATE INDEX owner_questionnaires_notice ON owner_questionnaires (notice_due_at) WHERE notice_due_at IS NOT NULL;

CREATE TABLE owner_questionnaire_answers (
    questionnaire_id BIGINT NOT NULL REFERENCES owner_questionnaires(id) ON DELETE CASCADE,
    question TEXT NOT NULL CHECK (question <> ''),
    -- What AumKeeper had, where it came from, and a note to the owner.
    known TEXT NOT NULL DEFAULT '' CHECK (char_length(known) <= 2000),
    known_from TEXT NOT NULL DEFAULT '' CHECK (known_from IN ('', 'store', 'staff')),
    note TEXT NOT NULL DEFAULT '' CHECK (char_length(note) <= 300),
    -- open: not answered. confirmed: what we had is right. corrected: it was
    -- wrong. answered: we had nothing. unsure: the owner doesn't know.
    state TEXT NOT NULL DEFAULT 'open' CHECK (state IN ('open', 'confirmed', 'corrected', 'answered', 'unsure')),
    answer TEXT NOT NULL DEFAULT '' CHECK (char_length(answer) <= 2000),
    answered_at TIMESTAMPTZ,
    applied_at TIMESTAMPTZ,
    applied_by_user_id BIGINT REFERENCES users(id) ON DELETE SET NULL,
    PRIMARY KEY (questionnaire_id, question)
);

CREATE TABLE owner_questionnaire_files (
    id BIGSERIAL PRIMARY KEY,
    questionnaire_id BIGINT NOT NULL,
    workspace_id BIGINT NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('logo', 'food', 'menu')),
    content_type TEXT NOT NULL CHECK (content_type IN ('image/jpeg', 'application/pdf')),
    data BYTEA NOT NULL CHECK (octet_length(data) BETWEEN 1 AND 5242880),
    digest BYTEA NOT NULL CHECK (length(digest) = 32),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    FOREIGN KEY (questionnaire_id, workspace_id) REFERENCES owner_questionnaires (id, workspace_id) ON DELETE CASCADE,
    UNIQUE (questionnaire_id, kind, digest)
);
