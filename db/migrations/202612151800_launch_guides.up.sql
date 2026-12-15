-- Seven-day launch guide (#387). Each day is an ordinary task on the board;
-- launch_guide_steps links it to its guide and day. Generation is idempotent:
-- one open guide per workspace and one task per (guide, day).
CREATE TABLE launch_guides (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    start_date DATE NOT NULL,
    created_by BIGINT REFERENCES users(id) ON DELETE SET NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    outcome TEXT NOT NULL DEFAULT '' CHECK (char_length(outcome) <= 2000),
    decision TEXT CHECK (decision IN ('continue', 'change', 'stop')),
    decision_note TEXT NOT NULL DEFAULT '' CHECK (char_length(decision_note) <= 1000),
    reviewed_by BIGINT REFERENCES users(id) ON DELETE SET NULL,
    reviewed_at TIMESTAMPTZ,
    review_task_id BIGINT REFERENCES tasks(id) ON DELETE SET NULL
);
CREATE UNIQUE INDEX launch_guides_one_open ON launch_guides(workspace_id) WHERE decision IS NULL;
CREATE INDEX launch_guides_workspace_idx ON launch_guides(workspace_id, id);

CREATE TABLE launch_guide_steps (
    guide_id BIGINT NOT NULL REFERENCES launch_guides(id) ON DELETE CASCADE,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    day SMALLINT NOT NULL CHECK (day BETWEEN 1 AND 7),
    task_id BIGINT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    PRIMARY KEY (guide_id, day),
    UNIQUE (task_id)
);
