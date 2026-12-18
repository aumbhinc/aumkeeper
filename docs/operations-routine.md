# Monthly operations routine

Tracking: #614. Quality has to hold without anyone remembering to check. On the 1st of every month, the **Monthly operations** workflow (`.github/workflows/monthly-ops.yml`) opens an issue with this checklist. Work through it in that issue, write notes there, and close it when done. It takes about 90 minutes. For an incident, use [incident-playbook.md](incident-playbook.md) instead.

**Who:** Claude does the parts marked *(Claude)*. The owner does the parts marked *(owner)*, because they need Fly, email or production access.

## 1. Restore rehearsal *(owner, about 45 minutes)*

Follow [database-recovery.md](database-recovery.md), "Rehearsal commands", steps 1 to 4 and step 7: snapshot, record totals, restore into `aumkeeper-db-drill`, compare totals, destroy the copy.

Record in the issue: the snapshot's age, the restore start and end times (the observed recovery time), whether the totals matched, and confirmation that the drill app is gone (`fly apps list`). Also check that daily snapshots are still being taken: `fly volumes snapshots list <vol_...> -a aumkeeper-db` should show one from the last 24 hours.

## 2. Dependency updates *(Claude; an authorized agent holding the LOCK merges after independent review)*

1. Review open Dependabot PRs (Go modules and GitHub Actions, opened weekly on Mondays). Merge-ready means CI is green and the release notes show no breaking change. Comment that on each PR, or explain what blocks it. Merges and deploys follow [AGENTS.md](../AGENTS.md) (Merging and deploying).
2. Check the **Quality gates** run on `main`. `govulncheck` also runs weekly; any finding is a P0 issue.
3. Check the Go version in `go.mod` against the latest Go patch release, and open a PR if it is behind.
4. Check the base images in the `Dockerfile` (`golang:1.26-bookworm`, `debian:bookworm`): the next deploy rebuilds with the latest patches. If no deploy happened this month, say so in the issue, so the owner can decide on a rebuild.

## 3. Alert test *(owner, 10 minutes)*

1. `fly ssh console -a aumkeeper-icy-smoke-5765 -C "/app/run-app alert-test"` should print `✅ Test alert sent`, and the email should reach every `ALERT_EMAILS` inbox (check spam).
2. Confirm the outside uptime monitor on `/readyz` (#45) still runs, and that its last notification test reached you by email and SMS.
3. Open **Actions → Production uptime** and confirm runs in the last day are green. The workflow is scheduled every 10 minutes, but GitHub runs scheduled workflows best effort and ran it only 19 times from 9 to 18 Dec 2026 (about twice a day), so expect only a few runs a day.
4. Confirm `SMOKE_SESSION` still works: the last **CI / Deploy** run shows no "did not accept SMOKE_SESSION" warning ([deploy-smoke.md](deploy-smoke.md)).

## 4. Review of error emails *(owner and Claude, 20 minutes)*

1. *(Owner)* Forward or summarise the month's `[aumkeeper.com alert]` emails into the issue: subject, count and request ID. No customer data.
2. *(Claude)* Group them by route and cause. Each real bug gets an issue, and each noisy alert that is not a bug gets a fix so it stops alerting. Link them in the monthly issue.
3. *(Owner)* Note any incident from the month that has no write-up, and open one using section 7 of the playbook.

## 5. Close the month

Write a three-line summary at the end of the issue: what was found, what was fixed, and what is still open. Then close the issue.

## Notes from past runs

| Month | Issue | Summary |
|---|---|---|
| 2026-12 | #614 | First run: dependency review and alert inventory done by Claude. The restore rehearsal and alert test wait for the owner (#45, #46). |
