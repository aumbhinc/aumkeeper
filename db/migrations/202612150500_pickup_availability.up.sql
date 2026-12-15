-- Pickup hours, closures, prep time, last-order cutoff and a merchant
-- pause (#523). A store with no hours keeps taking orders as before.
ALTER TABLE storefronts
    ADD COLUMN pickup_paused boolean NOT NULL DEFAULT false,
    ADD COLUMN pickup_prep_minutes integer NOT NULL DEFAULT 0 CHECK (pickup_prep_minutes BETWEEN 0 AND 720),
    ADD COLUMN pickup_cutoff_minutes integer NOT NULL DEFAULT 0 CHECK (pickup_cutoff_minutes BETWEEN 0 AND 720);

-- Weekly openings in the business's time zone. closes_minute at or before
-- opens_minute runs past midnight.
CREATE TABLE storefront_pickup_hours (
    id bigserial PRIMARY KEY,
    workspace_id bigint NOT NULL REFERENCES storefronts(workspace_id) ON DELETE CASCADE,
    weekday smallint NOT NULL CHECK (weekday BETWEEN 0 AND 6),
    opens_minute smallint NOT NULL CHECK (opens_minute BETWEEN 0 AND 1439),
    closes_minute smallint NOT NULL CHECK (closes_minute BETWEEN 1 AND 1440),
    CHECK (opens_minute <> closes_minute)
);
CREATE INDEX storefront_pickup_hours_workspace ON storefront_pickup_hours (workspace_id, weekday);

-- Whole days without pickup orders (holidays and other closures).
CREATE TABLE storefront_pickup_closures (
    workspace_id bigint NOT NULL REFERENCES storefronts(workspace_id) ON DELETE CASCADE,
    day date NOT NULL,
    note text NOT NULL DEFAULT '' CHECK (length(note) <= 120),
    PRIMARY KEY (workspace_id, day)
);
