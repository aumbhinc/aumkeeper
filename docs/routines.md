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
- **An import is read before it is saved (#1427).** `/routines/import` takes Excel (.xlsx, read by `internal/sheetimport`) or CSV, and both go through `routineRows` in `internal/services/routine_import.go`, so they refuse the same things. A preview shows every row; only the press of Add saves them, as drafts. The file is sent back with the preview, not kept. A workbook with more than one sheet asks which one; a hidden sheet is named and never read unasked. An Excel date, time or percentage where how_often or due_minutes belongs is refused with its row. `/routines/template` is a blank sheet with one example for each kind of timing; every column but due_minutes is formatted as text, so Excel doesn't turn 05:30 into a time.
- **An owner approves what they read.** If a draft changed after the page was opened, nothing is turned on.
- **AumKeeper staff prepare, the owner confirms (#1683).** With the `routines` scope of owner-granted support access (#870), or in a business nobody has claimed yet, staff can enter where the store is, what it has, who works at night, its shift times and kitchen hours, and prepare a set, at `/admin/prospects/{id}/routines`. Those answers are estimates. The owner's Routines page lists every one of them, and nothing can be turned on until the owner has confirmed them; an admin cannot confirm, and a later staff change asks again. Staff never turn a routine on, change or remove one, or confirm that a cook stays. While the business has a routine that is on or paused, staff can save nothing. Each save is one transaction (`WithSupportRoutines` in `internal/repository/support_routines.go`): it reads the grant while holding the business's row, so it waits for a revoke in progress, and the answers, their estimate mark and the record with the staff email are kept together or not at all. Turning routines on takes the same row and refuses over unconfirmed estimates. The owner's confirmation is recorded too. **Before rolling the code back past this change,** have no estimate waiting (`estimated_at` set): the older release does not know the mark and would turn such a set on.
- **Unknown facts stop it.** Who works at night, shift start times and kitchen hours must be given before routines that use them can be approved.
- **Jobs, not people.** A routine names a job. It shows to staff on shift whose job title contains it. If nobody on shift has the job, everyone on shift sees it, so night work never waits for someone at home. A person is attached only when an owner or admin picks one.
- **On shift** means clocked in during the last 16 hours, or on a published shift now. Only a real clock-in covers a job: a planned cook who never came hides nothing from the others. A critical round that is late shows to everyone on shift.
- **Never done by itself.** When the next round comes due, an unfinished one becomes missed. It counts for the shift, never against a person. A round can still be recorded for an hour after it was due, and shows as late.
- **Nothing is made up.** After downtime only the latest round appears, and only if there is still time to do it.
- **Once each.** A round is unique per routine and moment, so any number of machines may run the worker.
- **Proof is required.** Without every reading, note or photo asked for, a round stays open. A reading outside its limit is saved as typed and flagged.
- **Repairs are ordinary tasks**, named after the problem, unassigned, checked by a manager. Each report opens its own unless the person says it is one already open.
- **Checking:** an admin cannot approve their own round; an owner can, since they may be the only manager.
- **Not possible is an answer.** Instead of a reading or photo, a person can say why there is none. It is saved without a value, flagged, and a critical one is emailed to managers.
- **Emergencies need one tap** and open the steps at once. Managers are emailed at once about the events in `routines.Emergencies`, a fixed list, without what the person wrote. The email starts by saying that it is not a call for help and to call 911 first; so do the buttons and the steps. Deliveries, broken equipment and other critical work are emailed only when late. Several in one minute go in one email, the most serious in the subject.
- **One emergency, one report.** The same person reporting the same kind again within 10 minutes, for example after a reload, joins the first while it is open. The page then says so, and its link "Something else? Write what happened" opens a form that never joins an earlier report; only that form sent twice does. If they wrote something different both times, or somebody else reports it, it is a new one, also when Back brought the same form back.
- **Closed reports are private.** What someone reported is then read only by them, whoever recorded it, and owners and admins. Every emergency starts with people, never with stock or a photo.
- **Why it exists is always shown:** a law applies, a safety standard, protects people, or recommended. "Law applies" can cover only the limit; the source and "confirm" text say when how often is our advice. Only the owner can turn off one of the first three, and only after confirming.
- **Weakening counts as turning off.** `Loosens` compares an edit with what was there: rarer, at another time, slower, lower priority, another job, one named person, a dropped or moved step or reading. An admin cannot do that to a required routine; an owner must be sure. The Routines page lists what the store lacks or made weaker.
- **Pausing or removing** calls off rounds not due yet. Reports from people and work sent back stay open.
- **Alerts:** late or out-of-range critical rounds are emailed to owners and admins, at most one email an hour per business, to those with task emails on. An email that reached nobody goes back in the queue and is tried after 1, 2 and then every 5 minutes; when only some failed, just those are sent again, up to 8 tries in about half an hour. That second list is in memory, so a restart loses it. When the mail server never answers, the email may have arrived: an emergency goes to that person one more time, saying that it is the same report, and every other routine email is not sent again. One email may take 20 seconds. The Routines page warns when every owner and admin has task emails off.

- **Daily summary:** from 7 AM local time, owners and admins with task emails on get yesterday's numbers once: what a rule or safety needed and was not done, what was out of limits, and repairs. It names nobody.

`ROUTINES_DISABLED=true` (exactly that) stops the worker: no new rounds and no routine emails, **also none about emergencies**. Pages and buttons keep working. To switch one store off, pause its routines instead.

## Places and stores

An owner says where the store is and what it has (`Features` in `internal/routines/site.go`). `ForSite` drops what the store cannot need, then applies the rules in `internal/routines/jurisdictions`, state before city or parish. A place can add routines and tighten them. It cannot make one rarer or slower; the code refuses that. What the library could not settle for a place goes in `ask` and is shown to the owner. A state with no file gets the federal set only, and the page says so.

## Who works at night

The owner picks one person, two or more, or closed. `internal/routines/staffing` holds what each answer changes. Recommended work moves; nothing a rule or safety asks for is loosened.

- **One, alone:** no work outside, in the kitchen, or away from the counter. Cleaning, stocking and bins move to the afternoon. The clerk checks in every 2 hours, and a missed check-in is emailed. A cook closes the kitchen: during the night shift kitchen work shows only to people whose job title has Kitchen, Cook or Chef in it, even when it is late. Managers are emailed about late critical kitchen work. If the kitchen closes after the night shift starts, the owner must confirm that a cook stays; another closing time asks again, and more than 2 hours into the night is refused.
- **Two or more:** the usual night work, one person always at the counter.

- **Closed:** night rounds are dropped and the rest fall in the day.

Changing the answer changes nothing by itself: the set must be prepared again before it can be turned on. That moves what still reads as prepared and leaves the owner's own changes. What the new answer has no use for is removed, and comes back as a draft if the old answer does. `Alone` then checks the result, and one person alone cannot be left with work away from the counter or an open kitchen. The same check stops later edits, new hours and turning a routine back on. It cannot see that an imported routine takes someone away from the counter. A missed check-in is emailed at once, outside the hourly limit. Email is only a backup: the person on call watches the time.

The night is the shift that covers 3 in the morning. The check-ins (`every 2 hours night`) and the handover to the night clerk (`daily at 30 minutes before night`) follow the shift times, and check-ins that leave part of the night out are refused. The other times in the one-person plan suit a night from 22:00 to 06:00. For a longer night the page lists what to move.

## Can the crew do it?

`/routines/results` compares four weeks before the first routine was turned on with the latest one to four whole weeks since, a day at a time. The day it started is in neither. Before anything runs it shows the last four weeks and how complete the records are. A figure with thin records is left out and says why, because a guess would look like a result. It has no net profit: bills typed in the ledger and pay runs don't post to the journals, so a sum of the journals can show a profit that isn't there. The start is the day most of today's running routines were turned on. It names no person, and it does not claim that the routines caused a change. Steps for a new store are in `docs/routines-activation.md`.

`/routines/week` is the owner's weekly report: the last seven full days next to the four weeks before the start. It lists what got better, what got worse, what it took in hours and pay, and what is not solved: open repairs, required checks missed and readings outside a limit. The Monday email links to it and carries no amounts, because email is easy to forward.

`/routines/own.csv` downloads the routines a business wrote itself, to import at another store. Library routines stay out: each store prepares its own set, so that its own place and crew decide the rules.

`/routines/workload` starts from the published schedule for the coming week: for each shift, the day with the fewest people. Separately, it checks each night the schedule reaches, up to two weeks and at least 22:00 to 06:00, minute by minute, and names every night with fewer people than the owner said, also on the Routines page. When it can't check, it says so. It takes a crew for each shift and the share of a shift that is free, then plays four weeks, earliest deadline first. It shows the busiest day, what does not fit and why, and quieter times for recommended work. It never moves what a rule or safety asks for, and it changes nothing. The minutes in the library are estimates, not measurements.

## Adding to the library

Add a routine to a module in `internal/routines/library`, or a package to `Packages`. `go test ./internal/routines` refuses a bad one. Library text is public: never name a customer or a brand. If a limit or interval comes from a rule, put the rule in `source` and what the owner must check in `confirm`. Businesses keep their own copy, so a change reaches only sets prepared after it.

Rules used, checked 23 Dec 2026: FDA Food Code (165°F poultry, 135°F hot, 41°F cold, cooling in 2 and 6 hours), 40 CFR 280.35 and 280.36 (tank walkthroughs at least every 30 days and yearly, tests every 3 years), 280.40, 280.50 and 280.53 (yearly leak detection tests, reporting leaks and spills), 29 CFR 570.34 (fryer work under 16), NFPA 96 Table 12.4, read in NFPA's own published committee papers (hood inspection every 3 months for high-volume or 24-hour cooking), OSHA 29 CFR 1910.157, 21 CFR 1140 (tobacco: photo ID under 30, no sale under 21). Louisiana: LAC 51:XXIII (food), LAC 33:XI (tanks), LAC 55:V.3059 (kitchen fire systems every 6 months, extinguishers yearly), R.S. 26:933 and 934 (seller permits, for certified responsible vendors; not confirmed for every store). R.S. 26:911 (ID from every tobacco buyer), R.S. 47:9070 (lottery from 21), R.S. 3:4621 (pump service reports), LAC 33:XI.713 (fuel spills). Bossier City: code 6-9 and 6-10; its Sunday rule changed on 2 July 2024, and the Sunday hours come from news of that vote. Bossier Parish: seller training guides and Ordinance 4708. Confirm both on the store's permit. Also R.S. 47:818.62 and LAC 7:XXXV.321 (fuel prices on signs and pumps), LAC 7:XXXV.125 and 127 (registering scanners and scales). R.S. 3:4602 (what counts as a measuring device), Act 342 of 2026, R.S. 23:271 to 274 (optional counter staff sign). No lawyer has checked these. A 2025 bill on food-allergen training (SB 177) did not pass, and no later law was found. Brand rules can be stricter.

## Rolling back

Tell the stores first: with an older app their routines and emergency steps are gone from the screen. The migrations only add columns, so the app before it runs on the new schema. Undoing the migration loses why each routine is required; preparing the set again restores it.

## Not built yet

Aum drafting a set from a description, emailed weekly and monthly summaries, rounds inside Performance.
