# Task timing (Operation Aum Direct S0, #1224)

Measures the seven benchmark tasks in #1223 so each Edit Mode slice can be judged against today's dashboard. Founder-approved on 20 Dec 2026: first-party, consented, no personal data or typed input stored, built on `internal/growth`.

## Switching it on

Task timing is off unless `TASK_TIMING=on`. Turn it on in staging only: with it off (the default, and production), `/measure` and `/measure/record` answer 404 and nothing is recorded.

## Running a session

1. Sign in as a test owner on staging and open `/measure`.
2. Read the participant what is and isn't recorded. Enter their code (`P1`, `P2`, ...; never a name), tick the consent box and press **Start measuring**.
3. A small timing bar appears at the bottom left of every app page. Pick the task and whether it is the first or second try, press **Start**, let the participant do the task, then press **Done**, or **Give up** if they stop.
4. When the session ends, press **Stop measuring** on `/measure`. Signing out also ends it, and it ends by itself after four hours.

## Time saved by recommendations (#1576)

Four more tasks can be timed two ways: find what to reorder, find a product that loses money, say how last week went, and list what needs doing tomorrow. For these the bar also asks for the way: **Usual way** (stored as `dashboard`) or **New pages** (`direct`, meaning What to do next and Your brief). Let half the people start with one way and half with the other, or practice will look like time saved. `/admin/advice` compares only first tries, once five people finished a task each way, and claims no saving when a smaller share finished the new way.

## What is recorded

One row per attempt in `task_timing_runs`: participant code, task, method (`dashboard` today; `direct` once Edit Mode exists), attempt (1 or 2), finished or given up, time, taps and error count. No user, business, name, email, typed input, page address or page content. Nothing is stored unless a session was started on `/measure`.

**Retention:** rows are deleted 180 days after they were recorded (`TaskTimingRetentionDays`); the delete runs each time a new attempt is recorded, and the consent page says so. The facilitator should keep the list of who each participant code was no longer than that.

- **Time** runs from Start to Done or Give up, across page loads.
- **Taps** are pointer presses outside the timing bar.
- **Errors** are elements that appear with `role="alert"` or `aria-invalid="true"` while the task runs, plus any already on a page loaded during the task. A page that always shows an alert counts it on each load, so read error counts as a rough signal.

## Reading the results

`/admin/growth` (platform admins only) has a **Task timing (Aum Direct)** table: people, attempts, finished and given up, median time and median taps of finished attempts, total errors, and learning (the median of each participant's second-attempt time divided by their first). With 5 to 8 participants these are medians with every count shown, not statistical proof, as #1223's validation protocol says.

## Not done here

Running the baseline itself (internal testers on staging) and posting the medians on #1223 are people's work. The `direct` method is recorded once Edit Mode (#1225 onward) sets it.

Code: `internal/growth/tasktiming.go`, `api/handlers/task_timing.go`, `api/static/js/task-timing.js`, migration `db/migrations/202612221535_task_timing_runs.up.sql`. Tests: `TestTaskRunValidate`, `TestTaskReportMedians`, `TestTaskTimingConsentAndRecord`, `TestTaskTimingTable`.
