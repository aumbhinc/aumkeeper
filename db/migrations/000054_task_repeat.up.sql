-- Repeating tasks: when one is finished or cancelled, the next one is
-- created. repeat_spawned makes that happen at most once per task, even if
-- it is reopened and finished again.
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS repeat TEXT NOT NULL DEFAULT ''
    CHECK (repeat IN ('', 'daily', 'weekdays', 'weekly', 'monthly'));
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS repeat_spawned BOOLEAN NOT NULL DEFAULT FALSE;
