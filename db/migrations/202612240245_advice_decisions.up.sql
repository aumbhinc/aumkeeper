-- What an owner decided about a recommendation on /advice (#1472). A new
-- table only: nothing existing is changed or locked, and the release before
-- this one never reads it.
CREATE TABLE IF NOT EXISTS advice_decisions (
    id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    kind TEXT NOT NULL CHECK (char_length(kind) BETWEEN 1 AND 40),
    ref BIGINT NOT NULL,
    title TEXT NOT NULL CHECK (char_length(title) BETWEEN 1 AND 500),
    status TEXT NOT NULL CHECK (status IN ('approved', 'rejected', 'postponed')),
    -- The business's own date of the decision, and when it may be asked again.
    decided_on DATE NOT NULL,
    ask_again_on DATE NOT NULL CHECK (ask_again_on > decided_on),
    -- What the recommendation estimated, so that a much worse one is asked early.
    worth_cents BIGINT NOT NULL DEFAULT 0 CHECK (worth_cents >= 0),
    -- The figure to compare later; both NULL when the records had none.
    measure TEXT CHECK (measure IN ('gross', 'stock', 'overdue')),
    baseline_cents BIGINT,
    decided_by BIGINT REFERENCES users(id) ON DELETE SET NULL,
    decided_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    CHECK ((measure IS NULL) = (baseline_cents IS NULL)),
    -- One answer a day to one question: a double tap records it once.
    UNIQUE (workspace_id, kind, ref, decided_on)
);
