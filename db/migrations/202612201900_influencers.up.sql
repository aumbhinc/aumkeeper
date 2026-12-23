-- Aum Influencer registration (#1209, AI01-1; terminology #1196).
--
-- One registration per person, not per business: an Aum Influencer (an
-- accountant, developer, consultant and so on) may have no business of
-- their own. Credentials are what the person declares. A credential is
-- verified only while its latest row in influencer_verifications says
-- 'verified' and it has not expired; verification rows are only ever
-- added, so the record of who verified what, when and how is kept.
-- Credentials are added or removed, never edited, so a verification always
-- refers to exactly what was checked. No SSN, government ID or licence
-- numbers are collected.
CREATE TABLE influencers (
    user_id        BIGINT      PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    display_name   TEXT        NOT NULL CHECK (length(btrim(display_name)) BETWEEN 1 AND 120),
    classification TEXT        NOT NULL CHECK (classification IN
                     ('accountant', 'developer', 'consultant', 'engineer', 'creator',
                      'mentor', 'connector', 'legal_professional', 'other')),
    summary        TEXT        NOT NULL DEFAULT '' CHECK (length(summary) <= 2000),
    created_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    withdrawn_at   TIMESTAMPTZ
);

CREATE TABLE influencer_credentials (
    id          BIGSERIAL   PRIMARY KEY,
    user_id     BIGINT      NOT NULL REFERENCES influencers(user_id) ON DELETE CASCADE,
    kind        TEXT        NOT NULL CHECK (kind IN ('license', 'certification', 'degree', 'membership', 'other')),
    title       TEXT        NOT NULL CHECK (length(btrim(title)) BETWEEN 1 AND 160),
    issuer      TEXT        NOT NULL DEFAULT '' CHECK (length(issuer) <= 160),
    region      TEXT        NOT NULL DEFAULT '' CHECK (length(region) <= 80),
    expires_on  DATE,
    declared_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    removed_at  TIMESTAMPTZ
);
CREATE INDEX idx_influencer_credentials_user ON influencer_credentials(user_id) WHERE removed_at IS NULL;

CREATE TABLE influencer_verifications (
    id            BIGSERIAL   PRIMARY KEY,
    credential_id BIGINT      NOT NULL REFERENCES influencer_credentials(id) ON DELETE CASCADE,
    outcome       TEXT        NOT NULL CHECK (outcome IN ('verified', 'rejected', 'revoked')),
    method        TEXT        NOT NULL CHECK (length(btrim(method)) BETWEEN 1 AND 500),
    recorded_by   TEXT        NOT NULL CHECK (length(btrim(recorded_by)) > 0),
    recorded_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX idx_influencer_verifications_latest ON influencer_verifications(credential_id, recorded_at DESC, id DESC);
