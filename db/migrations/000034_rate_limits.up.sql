-- Rate-limit counters shared by every app machine. One row per limiter key
-- per fixed time window; old windows are deleted as they expire.
CREATE TABLE IF NOT EXISTS rate_limit_hits (
    key          TEXT        NOT NULL,
    window_start TIMESTAMPTZ NOT NULL,
    hits         INTEGER     NOT NULL DEFAULT 1,
    PRIMARY KEY (key, window_start)
);

CREATE INDEX IF NOT EXISTS rate_limit_hits_window_idx ON rate_limit_hits (window_start);
