CREATE TABLE public_industry_workflow_counts (
    day date NOT NULL,
    industry text NOT NULL,
    action text NOT NULL CHECK (action IN ('demo', 'tool')),
    clicks bigint NOT NULL DEFAULT 1 CHECK (clicks > 0),
    PRIMARY KEY (day, industry, action)
);
