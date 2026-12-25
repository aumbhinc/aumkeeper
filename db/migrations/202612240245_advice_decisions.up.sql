-- What an owner decided about a recommendation on /advice (#1472). A new
-- table only: no existing table is changed, and the release before this one
-- never reads it. Adding its foreign keys holds up writes to workspaces and
-- users for a moment, while the empty table is created.
CREATE TABLE IF NOT EXISTS advice_decisions (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    kind TEXT NOT NULL CHECK (char_length(kind) BETWEEN 1 AND 40),
    ref BIGINT NOT NULL,
    -- The month it is about, "2026-11", when next month's is another question.
    period TEXT NOT NULL DEFAULT '' CHECK (period ~ '^([0-9]{4}-[0-9]{2})?$'),
    title TEXT NOT NULL CHECK (char_length(title) BETWEEN 1 AND 500),
    status TEXT NOT NULL CHECK (status IN ('approved', 'rejected', 'postponed')),
    -- The business's own date of the decision, and when it may be asked again.
    decided_on DATE NOT NULL,
    ask_again_on DATE NOT NULL CHECK (ask_again_on > decided_on),
    -- What the recommendation estimated, so that a much worse one is asked early.
    worth_cents BIGINT NOT NULL DEFAULT 0 CHECK (worth_cents >= 0),
    -- What it counted when there was no estimate: units returned, days late.
    size BIGINT NOT NULL DEFAULT 0 CHECK (size >= 0),
    -- 1 now, 2 this week, 3 when there is time: more urgent is asked early too.
    urgency SMALLINT NOT NULL CHECK (urgency BETWEEN 1 AND 3),
    -- The figure to compare later; both NULL when the records had none.
    measure TEXT CHECK (measure IN ('gross', 'stock', 'overdue')),
    baseline_cents BIGINT,
    decided_by BIGINT REFERENCES users(id) ON DELETE SET NULL,
    decided_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CHECK ((measure IS NULL) = (baseline_cents IS NULL))
);
CREATE INDEX IF NOT EXISTS advice_decisions_newest ON advice_decisions (workspace_id, decided_on DESC, id DESC);
