CREATE TABLE public_growth_daily_counts (
    day DATE PRIMARY KEY,
    plans_generated BIGINT NOT NULL DEFAULT 0 CHECK (plans_generated >= 0)
);
