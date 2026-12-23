# Routines

Tracking: #1405. Work that comes back by the clock, the shift or an event, with proof that it was done.

| Part | Where |
|---|---|
| How often, templates, packages | `internal/routines` (plain Go, no database) and `internal/routines/library/*.json` |
| Storage | `internal/repository/routine_repo.go`, migration `*_routines` |
| Rules: who approves, who sees what, proof, repairs, reports | `internal/services/routine_service.go` |
| Worker, every minute on every machine | `internal/rounds` |
| Pages | `/routines`, `/routines/report`, `/rounds/{id}` and **Due now** on My Day |

## Rules the code keeps

- **Staging makes no work.** A set or an import is saved as drafts. Only the owner turns drafts on; an admin can prepare and edit them.
- **Unknown facts stop it.** Shift start times and kitchen hours must be given before routines that use them can be approved.
- **Jobs, not people.** A routine names a job. It shows to staff on shift whose job title contains it. If nobody on shift has the job, everyone on shift sees it, so night work never waits for someone at home. A person is attached only when an owner or admin picks one.
- **On shift** means clocked in, or on a published shift now.
- **Never done by itself.** When the next round comes due, an unfinished one becomes missed. It counts for the shift, never against a person. A round can still be recorded for an hour after it was due, and shows as late.
- **Nothing is made up.** After downtime only the latest round appears, and only if there is still time to do it.
- **Once each.** A round is unique per routine and moment, so any number of machines may run the worker.
- **Proof is required.** Without every reading, note or photo asked for, a round stays open. A reading outside its limit is saved as typed and flagged.
- **Repairs are ordinary tasks**, named after the problem, unassigned, checked by a manager. Each report opens its own unless the person says it is one already open.
- **Checking:** an admin cannot approve their own round; an owner can, since they may be the only manager.
- **Pausing or removing** calls off rounds not due yet. Reports from people and work sent back stay open.
- **Alerts:** late or out-of-range critical rounds are emailed to owners and admins, at most one email an hour per business, to those with task emails on.

`ROUTINES_DISABLED=true` stops the worker. Pages keep working and no new rounds appear.

## Adding to the library

Add a routine to a module in `internal/routines/library`, or a package to `Packages`. `go test ./internal/routines` refuses a bad one. Library text is public: never name a customer or a brand. If a limit or interval comes from a rule, put the rule in `source` and what the owner must check in `confirm`. Businesses keep their own copy, so a change reaches only sets prepared after it.

Rules used, checked 23 Dec 2026: FDA Food Code (165°F poultry, 135°F hot, 41°F cold, cooling in 2 and 6 hours), 40 CFR 280.35 and 280.36 (tank walkthroughs at least every 30 days and yearly, tests every 3 years), 280.40, 280.50 and 280.53 (yearly leak detection tests, reporting leaks and spills), 29 CFR 570.34 (fryer work under 16), NFPA 96, read through secondary sources (hood inspection every 3 months for high-volume or 24-hour cooking, suppression service every 6), OSHA 29 CFR 1910.157, 21 CFR 1140 (tobacco: photo ID under 30, no sale under 21). State and brand rules can be stricter.

## Not built yet

Aum drafting a set from a description, Excel import (needs `internal/sheetimport` from #1393), emailed weekly and monthly summaries, rounds inside Performance.
