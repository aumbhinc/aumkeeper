-- Four more tasks for the consented task timing (#1224), to measure owner
-- time saved by the recommendations and the brief (#1576). The table is only
-- written where TASK_TIMING=on (staging), so the check is quick to replace.
ALTER TABLE task_timing_runs DROP CONSTRAINT IF EXISTS task_timing_runs_task_check;
ALTER TABLE task_timing_runs ADD CONSTRAINT task_timing_runs_task_check
    CHECK (task IN ('change-price', 'fix-name', 'replace-photo', 'hide-sold-out', 'add-with-camera',
                    'change-headline', 'undo-change',
                    'find-reorder', 'find-loss', 'review-week', 'plan-tomorrow'));
