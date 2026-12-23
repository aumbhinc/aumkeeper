-- Operation Aum Direct S0 (#1224): consented, first-party task timing for
-- the seven benchmark tasks. One row per attempt at a task by a test
-- participant. No user, business, name, email, typed input or page content
-- is stored: only an opaque participant code (P1, P2, ...) chosen by the
-- person running the session, the task, the method and the numbers.
CREATE TABLE task_timing_runs (
    id          BIGSERIAL   PRIMARY KEY,
    participant TEXT        NOT NULL CHECK (participant ~ '^P[0-9]{1,3}$'),
    task        TEXT        NOT NULL CHECK (task IN ('change-price', 'fix-name', 'replace-photo',
                                                     'hide-sold-out', 'add-with-camera',
                                                     'change-headline', 'undo-change')),
    method      TEXT        NOT NULL CHECK (method IN ('dashboard', 'direct')),
    attempt     SMALLINT    NOT NULL CHECK (attempt BETWEEN 1 AND 2),
    outcome     TEXT        NOT NULL CHECK (outcome IN ('finished', 'abandoned')),
    duration_ms INT         NOT NULL CHECK (duration_ms BETWEEN 0 AND 3600000),
    taps        INT         NOT NULL CHECK (taps BETWEEN 0 AND 10000),
    errors      INT         NOT NULL CHECK (errors BETWEEN 0 AND 1000),
    recorded_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX task_timing_runs_report ON task_timing_runs (method, task);
