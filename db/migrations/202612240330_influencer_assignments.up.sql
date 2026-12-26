-- Assignments for Aum Influencers and their contribution record (#1212, #1213).
--
-- New tables only. The foreign keys to workspaces, users and
-- aum_access_grants take a brief lock on those tables, as every table with
-- a foreign key does; nothing is scanned or rewritten.
--
-- An assignment is an owner's request to one person, named by the email the
-- owner typed. specialist_id stays NULL until that person answers, so the
-- business never learns from it whether the email is registered. Access to
-- Aum's tools is not stored here: accepting issues a row in
-- aum_access_grants (grant_id), the only permission record the executor
-- reads, and ending the assignment revokes it in the same transaction.
CREATE TABLE influencer_assignments (
    id            BIGSERIAL   PRIMARY KEY,
    workspace_id  BIGINT      NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    request_key   TEXT        NOT NULL CHECK (length(request_key) BETWEEN 16 AND 64),
    created_by    BIGINT      REFERENCES users(id) ON DELETE SET NULL,
    invited_email TEXT        NOT NULL CHECK (length(invited_email) BETWEEN 3 AND 254),
    specialist_id BIGINT      REFERENCES users(id) ON DELETE SET NULL,
    title         TEXT        NOT NULL CHECK (length(title) BETWEEN 1 AND 120),
    scope         TEXT        NOT NULL CHECK (length(scope) BETWEEN 1 AND 2000),
    deliverables  TEXT[]      NOT NULL CHECK (cardinality(deliverables) BETWEEN 1 AND 10),
    tools         TEXT[]      NOT NULL CHECK (cardinality(tools) <= 32),
    ends_on       DATE        NOT NULL,
    ends_at       TIMESTAMPTZ NOT NULL,
    status        TEXT        NOT NULL DEFAULT 'invited' CHECK (status IN ('invited', 'active', 'declined', 'ended')),
    terms_version TEXT        NOT NULL DEFAULT '',
    accepted_at   TIMESTAMPTZ,
    declined_at   TIMESTAMPTZ,
    ended_at      TIMESTAMPTZ,
    ended_by      TEXT        NOT NULL DEFAULT '' CHECK (ended_by IN ('', 'owner', 'influencer', 'withdrawal')),
    grant_id      BIGINT      REFERENCES aum_access_grants(id) ON DELETE SET NULL,
    -- Length and last hash of the contribution record, so an entry removed
    -- from its end is noticed too.
    ledger_len    INTEGER     NOT NULL DEFAULT 0,
    ledger_head   TEXT        NOT NULL DEFAULT '',
    created_at    TIMESTAMPTZ NOT NULL,
    UNIQUE (workspace_id, request_key),
    UNIQUE (id, workspace_id),
    CHECK (ends_at > created_at AND ends_at <= created_at + interval '720 hours'),
    CHECK (status <> 'active' OR (accepted_at IS NOT NULL AND terms_version <> '')),
    CHECK (status <> 'declined' OR declined_at IS NOT NULL),
    CHECK (status <> 'ended' OR (ended_at IS NOT NULL AND ended_by <> ''))
);
CREATE INDEX idx_influencer_assignments_specialist ON influencer_assignments(specialist_id);
CREATE INDEX idx_influencer_assignments_invited ON influencer_assignments(invited_email) WHERE status = 'invited';

-- What was agreed, delivered, confirmed, disputed and rated, in order. Rows
-- are only ever added; a correction is a new row. Each row's hash covers
-- the row and the hash before it (internal/aum/assignment_ledger.go).
CREATE TABLE influencer_contributions (
    id            BIGSERIAL   PRIMARY KEY,
    workspace_id  BIGINT      NOT NULL,
    assignment_id BIGINT      NOT NULL,
    seq           INTEGER     NOT NULL CHECK (seq >= 1),
    kind          TEXT        NOT NULL CHECK (kind IN ('accepted', 'delivered', 'confirmed', 'disputed', 'ended', 'rated')),
    -- 1-based position in the assignment's deliverables, 0 for none.
    deliverable   INTEGER     NOT NULL DEFAULT 0 CHECK (deliverable BETWEEN 0 AND 10),
    note          TEXT        NOT NULL DEFAULT '' CHECK (length(note) <= 1000),
    rating        INTEGER     NOT NULL DEFAULT 0 CHECK ((kind = 'rated' AND rating BETWEEN 1 AND 5) OR (kind <> 'rated' AND rating = 0)),
    side          TEXT        NOT NULL CHECK (side IN ('business', 'influencer')),
    -- No foreign key: the row must not change when an account is removed.
    actor_id      BIGINT      NOT NULL,
    recorded_at   TIMESTAMPTZ NOT NULL,
    prev_hash     TEXT        NOT NULL CHECK (length(prev_hash) = 64),
    hash          TEXT        NOT NULL CHECK (length(hash) = 64),
    CHECK ((kind IN ('delivered', 'confirmed', 'disputed')) = (deliverable > 0)),
    UNIQUE (assignment_id, seq),
    FOREIGN KEY (assignment_id, workspace_id) REFERENCES influencer_assignments(id, workspace_id) ON DELETE CASCADE
);
-- Satisfaction is rated once.
CREATE UNIQUE INDEX influencer_contributions_one_rating ON influencer_contributions(assignment_id) WHERE kind = 'rated';

-- As audit_events (000048): append-only, except while the business itself is
-- being deleted.
CREATE FUNCTION preserve_influencer_contribution() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' AND current_setting('aumkeeper.delete_workspace', true) = OLD.workspace_id::text THEN
        RETURN OLD;
    END IF;
    RAISE EXCEPTION 'The contribution record is append-only';
END $$;
CREATE TRIGGER preserve_influencer_contribution BEFORE UPDATE OR DELETE ON influencer_contributions
    FOR EACH ROW EXECUTE FUNCTION preserve_influencer_contribution();
