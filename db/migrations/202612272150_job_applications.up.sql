-- Job applications (#467): a business shares one link, people apply without
-- an account, and an owner or admin decides from the Staff section.
CREATE TABLE IF NOT EXISTS hiring_pages (
    workspace_id BIGINT PRIMARY KEY REFERENCES workspaces(id) ON DELETE CASCADE,
    -- The public part of the link, /apply/{code}. Random, so links can't be
    -- guessed from a business's name or number.
    code TEXT NOT NULL UNIQUE CHECK (length(code) BETWEEN 10 AND 40),
    open BOOLEAN NOT NULL DEFAULT TRUE,
    -- The jobs offered, one per line; empty means any job.
    positions TEXT NOT NULL DEFAULT '' CHECK (length(positions) <= 2100),
    intro TEXT NOT NULL DEFAULT '' CHECK (length(intro) <= 1000),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS job_applications (
    id BIGSERIAL PRIMARY KEY,
    workspace_id BIGINT NOT NULL REFERENCES workspaces(id) ON DELETE CASCADE,
    first_name TEXT NOT NULL CHECK (length(btrim(first_name)) BETWEEN 1 AND 100),
    last_name TEXT NOT NULL DEFAULT '' CHECK (length(last_name) <= 100),
    email TEXT NOT NULL DEFAULT '' CHECK (length(email) <= 200),
    phone TEXT NOT NULL DEFAULT '' CHECK (length(phone) <= 40),
    position TEXT NOT NULL DEFAULT '' CHECK (length(position) <= 100),
    availability TEXT NOT NULL DEFAULT '' CHECK (length(availability) <= 500),
    experience TEXT NOT NULL DEFAULT '' CHECK (length(experience) <= 2000),
    -- One per form: a double tap or a resend stores the application once.
    token TEXT NOT NULL CHECK (length(token) BETWEEN 16 AND 100),
    status TEXT NOT NULL DEFAULT 'new' CHECK (status IN ('new', 'interview', 'declined', 'hired')),
    -- The manager's own note; the applicant never sees it.
    note TEXT NOT NULL DEFAULT '' CHECK (length(note) <= 1000),
    -- The staff record made by Hire.
    staff_id BIGINT REFERENCES staff(id) ON DELETE SET NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT job_applications_contact CHECK (email <> '' OR phone <> ''),
    CONSTRAINT job_applications_once UNIQUE (workspace_id, token)
);

CREATE INDEX IF NOT EXISTS job_applications_list ON job_applications (workspace_id, status, created_at DESC);
CREATE INDEX IF NOT EXISTS job_applications_recent ON job_applications (workspace_id, created_at);
CREATE INDEX IF NOT EXISTS job_applications_staff ON job_applications (staff_id) WHERE staff_id IS NOT NULL;
