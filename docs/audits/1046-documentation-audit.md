# Documentation audit 1046: first slice

Issue #1046, "Operation Institutional Memory". Audited on the checkout at branch `claude/1046-institutional-memory`, 18 Dec 2026. Method: read the docs, then checked named routes, environment variables, workflows, migrations, plan amounts and file paths with grep. Each finding gives the document line, what it says, what contradicts it, and a one-line fix. This audit changes no existing file. The index is [../README.md](../README.md).

## Outdated

- `docs/production-configuration.md:11-12`: plan table says Standard USD $69 per month and Specialist USD $500 per location per week. Code says the plan is named Intelligent at 6900 cents a month and Specialist is 69000 cents a week (`internal/domain/subscription.go:153,163`); `AGENTS.md:39` says $69 and $690. Fix: rewrite the table to match the code and AGENTS.md, and re-check lines 14 and 23.
- `docs/commercial-playbook.md:7,9,30`: states Standard $69/month and Specialist $500/location/week and builds the unit economics on them. Same contradicting sources as above; `docs/public-pages-audit.md:76` already flags the $500 versus $690 conflict as an owner question. Fix: the Founder confirms the Specialist price, then update the playbook and its margin figures.
- `docs/commercial-policy-signoff.md:10`: "Confirm $69 monthly Standard subscription". The plan is now named Intelligent (`subscription.go:153`). Fix: rename and re-confirm.
- `docs/private-beta.md:10,22`: "willingness to pay $69/month" and "paid Standard subscription". Same plan rename. Fix: use "Intelligent".
- `docs/billing-audit.md:37`: says that until #639 (PR #752) lands, an order naming `intelligent` is refused. `internal/domain/subscription.go:150,244` already accepts `intelligent` as a plan name. Fix: delete the paragraph or state the current behaviour.
- `docs/migrations.md:18` (and `AGENTS.md:61`): says to add the next number as `NNNNNN_name`. The newest migrations use 12-digit timestamps (`db/migrations/202612172200_aum_memory.up.sql`), and the same doc uses one at line 57 (`202612140600_storefront_pickup_details`). Fix: describe both naming schemes and say which one new migrations use.
- `docs/tenant-isolation-audit.md:8`: "public checkout is GET-only at this baseline". `cmd/myapp/main.go:573` registers `POST /shop/{slug}/cart/checkout` when `STOREFRONT_ORDERS_ENABLED=true` and the signing key is at least 32 bytes (`main.go:445`). Fix: restate the baseline and add the POST route to the matrix.
- `docs/commerce-release-scope.md:9`: "No POST checkout route registered". Contradicted by `main.go:573` and by the same file at line 32 (`TestGuestCheckoutReleaseGates` submits pickup orders). Fix: update "Current main inspection" to say the route exists behind the flag.
- `docs/assistant.md:145`: "the session planner once it merges". The planner is wired in `main.go:959` (`NewClaudePlanner`). Fix: remove "once it merges".
- `docs/project-workspaces-audit.md:17-18`: says business memory is unmerged, the table `aum_memories` is in a migration "on that branch" (`202612160500_aum_memory.up.sql`), and that `internal/aum/memory` is on a branch. Main has `db/migrations/202612172200_aum_memory.up.sql` and `internal/aum/memory/`; the cited file name does not exist. Fix: mark the audit historical or update the memory section.
- `docs/incident-playbook.md:20,55` and `docs/operations-routine.md:13`: "Only the owner merges or deploys" and "the owner merges". `AGENTS.md:22,46` makes the merge executor merge without asking the founder. Fix: change both to refer to the merge executor.
- `docs/production-configuration.md:21` and `docs/staging.md:45`: refer to `SSN_ENCRYPTION_KEY`. No Go, SQL, YAML or TOML file reads it; `cmd/myapp/staff_edit_test.go:20` says SSN inputs are obsolete. Fix: state whether the key is retired, and if so keep only the backup-and-preserve instruction for old ciphertext.
- `docs/us-regional-retail-verification.md:3`: evidence ran on Go 1.27.5; `go.mod` says Go 1.26.12. Fix: keep as historical evidence and say so in the file.

## Contradictory

- Plan names and prices: `AGENTS.md:39` (Intelligent $69/month, Specialist $690/week) against `docs/production-configuration.md:11-12`, `docs/commercial-playbook.md:7,9` (Standard, Specialist $500/week). The code agrees with AGENTS.md (`subscription.go:153,163`). Fix: one plan table, in one place, linked from the others (see Duplicated).
- Who merges: `AGENTS.md:22,46` (merge executor merges; founder not asked) against `docs/incident-playbook.md:20` ("Only the owner merges or deploys"). Fix: as in Outdated.
- Stripe on or off: `AGENTS.md:39` says automated Stripe billing stays off until the founder authorizes it. `docs/production-configuration.md:19` tells the operator to configure live Stripe keys and the webhook, and `cmd/myapp/main.go:1102` registers the webhook route unconditionally. Whether card payments are active depends only on environment variables (`api/templates.go:18`). The docs do not say which state is intended now. Fix: state in AGENTS.md or the production-configuration doc which secrets must stay unset until authorization.
- Launch offer: `AGENTS.md:39` says the earlier launch offer is retired for new orders. `internal/domain/subscription.go:207-223` still defines a first-year fee of 16900 cents or 6900 cents, and `api/handlers/billing.go:398` still renders it. `docs/public-pages-audit.md:50` mentions the "old $169/$69" offer. Whether the code path is reachable for new orders was not checked. Fix: confirm and document the actual behaviour.
- Pre-push test command: `AGENTS.md:54,57` says `go test -race -count=1 ./...` and that CI runs "the same checks"; `.github/workflows/ci.yml` runs `go test -p 1 -race -count=1 ./...`. Fix: add `-p 1` to AGENTS.md or explain it.
- Commerce route status: `docs/commerce-release-scope.md:9` against `:32` of the same file (see Outdated).

## Duplicated

- Plan prices appear in `AGENTS.md:39`, `docs/production-configuration.md:11-12`, `docs/commercial-playbook.md:7,9`, `docs/private-beta.md:10`, `docs/commercial-policy-signoff.md:10`, `docs/assistant.md:149` and `docs/billing-audit.md`. Fix: one plan table; others link to it.
- Staging promotion flow: `docs/migrations.md:7` repeats `docs/staging.md:5-11`. Fix: link instead of restating.
- Rollback by hand: `docs/deploy-smoke.md:74-82`, `docs/incident-playbook.md:45-55` and `docs/migrations.md:29-53` each carry commands. Fix: keep the commands in deploy-smoke.md and migrations.md; link from the playbook.
- Staging rollback drill: `docs/deploy-smoke.md:72`, `docs/staging.md:51` and `docs/migrations.md:53`. Fix: keep it in staging.md.
- Email setup and checks: `docs/production-configuration.md:20`, `docs/email-deliverability.md:1-9` and `docs/monitoring.md:17-25`. Fix: production-configuration.md links to email-deliverability.md for DNS and inbox tests.
- Recovery steps: `docs/incident-playbook.md:57-64` summarises `docs/database-recovery.md`. Acceptable if it only links; check for drift whenever either changes.
- Repository docs list: `AGENTS.md:64-70` lists six documents and duplicates this index. Fix: replace with a link to `docs/README.md`.
- Release gates: `docs/commercial-release-gate.md:25-30` and `docs/production-configuration.md:19-24` both cover backups, monitoring and rollback rehearsal.

## Incomplete

- `docs/production-configuration.md:38-47`: the evidence table is empty. The doc says no production state is verified.
- `docs/database-recovery.md:25`: says the restore rehearsal has not been run against production snapshots. `docs/database-recovery.md:18` records production facts "checked 2026-12-10", which this audit cannot confirm.
- `docs/email-deliverability.md`: a procedure only. It records no SPF, DKIM or DMARC result and gives no status for #40.
- `docs/tenant-isolation-audit.md:3`: says it is an initial route inventory and not a security sign-off.
- `docs/legal-review-draft.md:3-5`: sample wording, not approved. `docs/rewards/approvals.csv` lists all three programs as `disabled` with no decision recorded.
- `docs/aum-intelligence-design.md:3`: a proposed design, not implemented.
- `AGENTS.md:64-70`: lists 6 of the 51 documents covered by this index.
- No document covers: a local development setup, a list of every environment variable and what reads it, the role and permission model outside the test matrix, the Shopify position, or customer support procedure. A search for "Shopify" in `docs/` and `AGENTS.md` found no match.
- `docs/assistant.md:161`: "start saving once signed-in routing (#900) lands". Status of #900 not checked.

## Not checked

- Any production state: Fly apps, machines, volumes, snapshots, secrets, DNS, SMTP, Stripe mode, uptime monitors, GitHub repository variables and secrets. Statements such as `docs/incident-playbook.md:5` and `docs/database-recovery.md:18-21` were not confirmed.
- Whether `STAGING_ENABLED` is set and whether staging exists.
- Issue and pull request numbers and statuses (#38, #40, #45, #46, #47, #141, #234, #752, #900 and others). No `gh` access was used.
- The smoke check table in `docs/deploy-smoke.md:13-21` against `internal/smoke`; exit codes at line 90 against `cmd/deploycheck`.
- Staging guard behaviour in `docs/staging.md:19-25`; only that the named test files exist.
- The behaviour claimed in `docs/transaction-contracts.md`, `docs/register-audit.md`, `docs/audits/537`, `543`, `545`, `547` and `567`, and the rows of `docs/tenant-isolation-audit.md` beyond the route names. Commit hashes cited in them were not checked.
- `docs/action-coverage.json` against the routes; only the enforcing test file was found.
- `docs/design-directive.md`, `docs/color.md`, `docs/type-and-layout.md` against templates and CSS.
- `docs/legal-review-draft.md`, `docs/commercial-policy-signoff.md` and `docs/rewards/*`: legal, tax and policy content, including `docs/rewards/jurisdictions.csv`. The entity name and address used in them were not confirmed.
- `docs/business-os.md` requirements beyond the four route lines, and the `09bc9c5` pin.
- Whether the launch-offer code (`subscription.go:207-223`) is reachable for new orders.
- Links to external web pages and GitHub issues. Relative links between documents and file paths in backticks were checked and the only misses were `docs/project-workspaces-audit.md:18` (see Outdated) and artefact names such as `manifest.json`.
- Anything that needs running code: tests were not run, no workflow was run.
