DELETE FROM task_timing_runs WHERE task IN ('find-reorder', 'find-loss', 'review-week', 'plan-tomorrow');
ALTER TABLE task_timing_runs DROP CONSTRAINT IF EXISTS task_timing_runs_task_check;
ALTER TABLE task_timing_runs ADD CONSTRAINT task_timing_runs_task_check
    CHECK (task IN ('change-price', 'fix-name', 'replace-photo', 'hide-sold-out', 'add-with-camera',
                    'change-headline', 'undo-change'));
