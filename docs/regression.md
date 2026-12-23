# Regressions: detection, investigation and recovery

Founder Executive Order "Operation Aum Regression" (20 Dec 2026). Related: #1199 (Aum Compassion), #1201 (Aum AI), #776 (governance).
Code: `internal/regress` (decisions), `cmd/regresscheck` (GitHub history and issue filing). Workflow: `.github/workflows/uptime.yml`.

## What counts as a regression

A failure is a **regression** only when the same check, page or workflow **worked before**. The investigator says which of these a failure is, and files an issue only for the first:

| Verdict | Meaning | What happens |
|---|---|---|
| `regression` | It passed earlier and is now failing at least twice in a row | One issue is filed or updated |
| `unconfirmed` | Failing once after passing; may be a blip | Nothing filed; the workflow run is still red |
| `no-baseline` | It has never passed in the history read | Not a regression: a missing feature, unfinished customer setup or a defect that was always there. Handled as an ordinary issue (#1199 / #1201 incidents), never as a rollback |
| `healthy` | The newest probe passed | Nothing |

Never assume a regression without evidence: a customer report of something "not working" is first checked for a last working version.

## The seven steps, and who does each

| Step | Done by |
|---|---|
| 1. Last known working version | `regresscheck`: newest passing probe before the failing streak, and the production commit live then (newest successful `CI / Deploy` push run on `main` finished before it) |
| 2. What changed | `regresscheck`: GitHub compare between the two commits, grouped into migrations, dependencies, configuration and workflows, feature flags (`internal/domain/early_access.go` and files named `*flag*`), code and templates. When the same release was live before and after, it says so: the cause is infrastructure, data, secrets or an outside service, and no commit is blamed |
| 3. Before and after | The issue states both commits and times; the agent compares behaviour on each (staging, tests, or the deploy smoke check) |
| 4. Reproduce and isolate | The claiming agent. Bisect inside the window if no suspect is obvious. Suspects are ranked by how many non-test files they touched |
| 5. Smallest safe fix or rollback | `regresscheck` recommends: revert the suspect commit in a PR. A redeploy of the last good image is named as a **candidate** only when every changed file was seen and none is a migration, in the comparison or in any single commit. When GitHub cuts a list off (300 files), a commit can't be read or more than 30 commits are in the window, it says the evidence is incomplete and offers no rollback; with migrations, a person decides by `migrations.md` |
| 6. Regression test | The claiming agent, in the same PR as the fix: fails before, passes after |
| 7. Review, deploy, verify | Under `AGENTS.md`: independent review at the exact head, green CI, LOCK on #776, smoke check, then the same probe passing on the new release, logged on the issue |

The investigator only reads and files issues. It never deploys, rolls back, merges, changes settings or touches customer data. Its token has `contents: read`, `actions: read` and `issues: write` on this repository, nothing more.

## Issues

One issue per **episode**: same check, same last good release. The issue body carries a hidden fingerprint line; a rerun comments "still failing" on the open issue instead of opening another. A new episode (after a fix, the check fails again from a different good release) opens a new issue.

Each issue holds: what stopped working, when it last worked, suspected change and evidence, affected customers and business impact, recommended fix or rollback, accountable agent (the first authorized agent to claim it) and verification criteria. It holds no customer names, contact details or order contents.

## Founder notification

Only when customer impact is critical. Today that is production uptime (`/`, `/healthz`, `/readyz`): a new regression issue emails `ALERT_EMAILS` through the same SMTP settings as deploy alerts. Repeats of the same episode do not email again. Everything else goes to agents through the issue.

## Running it by hand

```sh
# A check's own history (needs GITHUB_TOKEN with actions:read; -dry-run files nothing)
go run ./cmd/regresscheck probe -check-id uptime -workflow uptime.yml -dry-run

# A window an agent already knows, for example from a customer report
go run ./cmd/regresscheck investigate -good <last-working-sha> -bad <failing-sha> -check "Online checkout" -check-id checkout -dry-run
```

## Limits (honest status)

- **Two-minute target is not met yet.** The trigger is the uptime workflow, and GitHub ran it about twice a day from 9 to 18 Dec 2026 (see `monitoring.md`), not every 10 minutes. Meeting two minutes needs the outside one-minute monitor from `monitoring.md` (#45, founder action) calling this workflow with `workflow_dispatch`, or an equivalent push trigger.
- Probes cover the public site and database only. Customer workflows (storefront, checkout, POS sale) are not probed yet; see Next.
- "Live at time T" comes from successful `CI / Deploy` runs. A deploy that ended green because a newer commit was already live (`deploy-smoke.md`, rule 2) still counts; an image deployed by hand outside CI is not seen.

## Next slices

1. Deploy smoke-check failures (`deploy-fly.yml`) file through the same investigator, with the window known exactly.
2. A synthetic customer-workflow probe (store page, product link, guest order form) against a staging store, so storefront regressions are caught before customers see them.
3. Aum AI incidents (#1203): a customer-reported incident whose workflow has a recorded success gets `investigate` run with that window; one without becomes a `no-baseline` incident.

## Example: a new store's page answers 404

The business is fictional; the pattern is the one to recognise.

**Report:** the owner of Example Bakery says "my store link stopped working".

**Verdict: not a regression** (`no-baseline`: a defect that was always there, plus unfinished setup).

- The store never had a working version. `/shop/{slug}` serves only a saved storefront that is switched on, and this one was never saved, so every link answered 404.
- It was never saved because the web address box refused a pasted full link. That rule was in every earlier version of the page, so no release introduced it.
- The right fix is forward, with a test. A rollback would not help: there is no earlier working release to return to.
- After the fix is live the owner still has to save the address and put the store online. Until then a 404 is correct.
