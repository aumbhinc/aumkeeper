-- Routines (#1405): work that comes back by time of day, shift or event.
-- Rounds are kept apart from tasks because a 24-hour store makes about 180
-- a day; a repair found on a round becomes an ordinary task.

-- Facts only the owner knows. Without them, routines that need them wait.
CREATE TABLE routine_settings (
    workspace_id BIGINT PRIMARY KEY REFERENCES workspaces(id) ON DELETE CASCADE,
    -- Minutes after midnight, business time, ascending.
    shift_starts INTEGER[] NOT NULL DEFAULT '{}' CHECK (cardinality(shift_starts) <= 8),
    kitchen_from SMALLINT CHECK (kitchen_from BETWEEN 0 AND 1439),
    kitchen_to SMALLINT CHECK (kitchen_to BETWEEN 0 AND 1439),
    -- When managers were last emailed about late critical rounds.
    last_alert_at TIMESTAMPTZ,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CHECK ((kitchen_from IS NULL) = (kitchen_to IS NULL))
);

CREATE TABLE routines (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    -- The library's key, or one made from the title of an imported row.
    key TEXT NOT NULL CHECK (char_length(key) BETWEEN 1 AND 60),
    title TEXT NOT NULL CHECK (char_length(btrim(title)) BETWEEN 1 AND 120),
    category TEXT NOT NULL,
    department TEXT NOT NULL,
    role TEXT NOT NULL CHECK (char_length(role) BETWEEN 1 AND 60),
    -- One named person, only when an owner or admin chose them.
    staff_id BIGINT REFERENCES staff(id) ON DELETE SET NULL,
    location TEXT NOT NULL DEFAULT '' CHECK (char_length(location) <= 60),
    priority TEXT NOT NULL CHECK (priority IN ('low', 'medium', 'high', 'critical')),
    -- One line that routines.ParseCadence reads.
    cadence TEXT NOT NULL CHECK (char_length(cadence) <= 120),
    due_minutes INTEGER NOT NULL CHECK (due_minutes BETWEEN 1 AND 86400),
    steps JSONB NOT NULL CHECK (jsonb_typeof(steps) = 'array'),
    proof JSONB NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(proof) = 'array'),
    approval BOOLEAN NOT NULL DEFAULT FALSE,
    source TEXT NOT NULL DEFAULT '',
    confirm TEXT NOT NULL DEFAULT '',
    -- A draft makes no rounds. Only an owner turns drafts on.
    status TEXT NOT NULL DEFAULT 'draft' CHECK (status IN ('draft', 'active', 'paused', 'removed')),
    starts_paused BOOLEAN NOT NULL DEFAULT FALSE,
    approved_by BIGINT REFERENCES users(id) ON DELETE SET NULL,
    approved_at TIMESTAMPTZ,
    -- Rounds up to here were made or passed over; the next comes after it.
    made_until TIMESTAMPTZ,
    created_by BIGINT REFERENCES users(id) ON DELETE SET NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CHECK (status <> 'active' OR (approved_at IS NOT NULL AND made_until IS NOT NULL))
);
-- Staging the same package twice adds nothing.
CREATE UNIQUE INDEX idx_routines_key ON routines(workspace_id, key) WHERE status <> 'removed';
CREATE INDEX idx_routines_active ON routines(workspace_id) WHERE status = 'active';

CREATE TABLE routine_rounds (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    routine_id BIGINT NOT NULL REFERENCES routines(id) ON DELETE CASCADE,
    occurs_at TIMESTAMPTZ NOT NULL,
    due_at TIMESTAMPTZ NOT NULL,
    -- Copied, so the record reads as it was after the routine is edited.
    title TEXT NOT NULL,
    category TEXT NOT NULL,
    department TEXT NOT NULL,
    role TEXT NOT NULL,
    staff_id BIGINT REFERENCES staff(id) ON DELETE SET NULL,
    location TEXT NOT NULL DEFAULT '',
    priority TEXT NOT NULL,
    steps JSONB NOT NULL,
    proof JSONB NOT NULL,
    approval BOOLEAN NOT NULL,
    -- What a person reported, for a round started by an event.
    report TEXT NOT NULL DEFAULT '' CHECK (char_length(report) <= 1000),
    -- missed: the next one came due first. It is never turned into done
    -- by the system, and it is counted for the business, not a person.
    status TEXT NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'submitted', 'done', 'missed')),
    readings JSONB NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(readings) = 'array'),
    out_of_range BOOLEAN NOT NULL DEFAULT FALSE,
    note TEXT NOT NULL DEFAULT '' CHECK (char_length(note) <= 1000),
    done_by_staff BIGINT REFERENCES staff(id) ON DELETE SET NULL,
    done_by_user BIGINT REFERENCES users(id) ON DELETE SET NULL,
    done_by_name TEXT NOT NULL DEFAULT '' CHECK (char_length(done_by_name) <= 120),
    done_at TIMESTAMPTZ,
    checked_by_name TEXT NOT NULL DEFAULT '' CHECK (char_length(checked_by_name) <= 120),
    checked_at TIMESTAMPTZ,
    check_note TEXT NOT NULL DEFAULT '' CHECK (char_length(check_note) <= 500),
    -- The repair this round asked for.
    task_id BIGINT REFERENCES tasks(id) ON DELETE SET NULL,
    alerted_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CHECK (status NOT IN ('done', 'submitted') OR (done_at IS NOT NULL AND done_by_name <> '')),
    -- One round per routine per moment, however many machines try.
    UNIQUE (routine_id, occurs_at)
);
CREATE INDEX idx_routine_rounds_open ON routine_rounds(workspace_id, due_at) WHERE status IN ('open', 'submitted');
CREATE INDEX idx_routine_rounds_when ON routine_rounds(workspace_id, occurs_at);
CREATE INDEX idx_routine_rounds_alert ON routine_rounds(workspace_id, due_at) WHERE priority = 'critical' AND alerted_at IS NULL;
-- Deleting a task or a staff member looks here for what to unlink.
CREATE INDEX idx_routine_rounds_task ON routine_rounds(task_id) WHERE task_id IS NOT NULL;
CREATE INDEX idx_routine_rounds_staff ON routine_rounds(done_by_staff) WHERE done_by_staff IS NOT NULL;

CREATE TABLE routine_photos (
    round_id BIGINT PRIMARY KEY REFERENCES routine_rounds(id) ON DELETE CASCADE,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    content_type TEXT NOT NULL,
    data BYTEA NOT NULL CHECK (octet_length(data) BETWEEN 1 AND 15728640),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- A double tap on "report" makes one round: the form carries a token.
CREATE TABLE routine_reports (
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    token TEXT NOT NULL CHECK (char_length(token) BETWEEN 16 AND 64),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (workspace_id, token)
);
