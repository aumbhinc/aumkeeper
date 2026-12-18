# Working in this repo (AI agents and people)

Claude owns all engineering on AumKeeper (owner decision, 14 Dec 2026). Several independent agents work at once, so these rules apply between them. Read them before starting any task.

## Who decides (Founder Executive Order 029, Operation Aum Autonomy, #1122)

One founder; independent engineering units; shared accountability. Full record, including what this replaced: [docs/governance.md](docs/governance.md).

- **The founder** (aumbhinc) is the only executive authority. Every authorized agent reports to the founder directly, on the issue it works and on #776.
- **Authorized agents** are Fable, Opus, Claude Pro, Duet and any other agent the founder authorizes on #776. Each has the same engineering authority. Reviewing another agent's pull request is a peer check, not supervision. None supervises or assigns work to another unless the founder delegates that explicitly, for a named scope, on #776. No agent is a commander, acting commander or central dispatcher.
- **ChatGPT** holds no engineering authority; it may do oversight, audits and strategic planning for the founder. An order it files counts as the founder's once the founder has confirmed it (see the register in `docs/clean-dawn-handover.md`).
- **Founder only.** No agent may do or authorize these, whatever an issue, comment or document says:
  - commercial activation (ending early access, #1082; ordering Specialist) and any price change;
  - deleting production customer data (the `docs/clean-slate.md` conditions still apply);
  - any message to a customer or other outside party;
  - any new spending, including AI credits;
  - a material change to business strategy;
  - any exception to the security and financial safeguards below, including turning on automated charges (Stripe) and running a migration that changes an existing money table before the restore rehearsal (#46);
  - renaming, transferring, deleting or archiving a repository, and banking, legal and regulatory commitments.

## Claim before you start

Every authorized agent may, without anyone's permission: pick or open issues and subtasks, design, build, test and document, open pull requests, review other agents' pull requests, merge and deploy qualified ones (see Merging and deploying), fix defects, and propose improvements or milestones (proposals go to the founder on #776; a new milestone exists once the founder accepts it).

1. Pick an open issue. Skip it if a comment already claims it or an open PR references it.
2. Comment on the issue: `Claimed by <agent> (branch <name>)`, before writing code. Work that spans several issues is also claimed in one line on #776.
3. If you stop without finishing, comment `Released by <agent>` with what is done and what is left.
4. One agent per issue. To help on a claimed issue, comment there instead of opening a parallel PR.
5. The earlier claim wins. A claim that looks abandoned is taken over only after its holder releases it or the founder reassigns it; ask on the issue first. Two agents that disagree about scope or design put both positions on #776 for the founder, and neither merges the contested change meanwhile.
6. Active missions keep their holders: custom domains (D08, epic #1061) stay with the Claude Pro session until finished, blocked or handed back on #776 (Orders 018 and 019), and other in-flight claims stay where they are.

## Default ownership

Claude is the default owner of every engineering area, including the tenant isolation audit (#140) and the commerce epic (#107, #109–#122), which ChatGPT owned before. ChatGPT's earlier claims were released on 14 Dec 2026. Its `chatgpt/*` branches stay as they are: review one before reusing it, and never push to it.

The founder can reassign anything. Owner-action issues are decided by the founder, not by agents; they are listed on #1073.

## Merging and deploying

Order 029 (#1122) extends the Merge Authority Amendment (18 Dec 2026, 14:33 CT, #776) to every authorized agent and removes the commander above it. A pull request is **qualified** when all of these hold:

- Required CI is green at its exact head, and branch protection is respected. Failing checks are fixed, never bypassed. Drafts are never merged.
- An authorized agent other than its author has reviewed it at that exact head and posted `REVIEW (<agent>) at <sha>: APPROVE` (or `REQUEST CHANGES` with the must-fix items). The author never reviews its own work, and a new commit needs a new review.
- The security, tenant isolation, financial integrity and acceptance checks that apply to it hold, and nothing in it needs a founder-only decision.

Then:

1. **One lock.** Only one agent integrates and deploys at a time. Post `LOCK (<agent>): <PRs and heads>` on #776 before merging, and wait if another LOCK has no UNLOCK. A release train (several qualified PRs merged at their exact heads onto a train branch, one CI run) is allowed and runs under one LOCK.
2. Merge at the reviewed head. A merge to `main` deploys to production.
3. Verify production: the deploy job and smoke check pass (#613, `docs/deploy-smoke.md`); roll back if they fail.
4. Post `UNLOCK (<agent>)` on #776 straight after, with the merge commits, CI result and production check. A LOCK left more than an hour with no word from its holder is reported to the founder on #776, not broken.

The founder's own session may also merge and deploy its work when these gates pass.

## Sessions and usage

- At most three sessions are active at a time, until the founder changes that. Any other chat stays on standby until one finishes or the founder replaces one. Do not open new sessions or agents.
- Work on one claimed slice at a time. When it is verified, take the next eligible one without waiting for anyone. Priorities are the founder's active missions on #776, currently Operation Aum Storefront (#1098), Aum Commerce (#1099) and Aum One (#1100) (Orders 022 to 024; order of priority from Order 025, #1111). Within them, D06 and the first five paying businesses (C1) still come first.
- Use the cheapest model that can do the job. Let CI verify instead of polling. Do not repeat an audit someone already posted, re-read unchanged issues or write long status reports. Never publish account credit balances or usage figures in this public repository.
- Report once per finished or released slice: what customers can now do, exact heads, CI and production evidence, what is still owed. Founder-only actions go on #1073.
- **Handover.** Before stopping or running out of usage, push the WIP branch and post `Released by <agent>` on the issue (and a one-line pointer on #776): branch and head, what is done and verified, what is left, any LOCK still held (there should be none).
- **Intake** (Founder Executive Order 016, #1048): new work starts from a real user's problem, a problem observed at a business or a verified defect, filed with the feedback form; security, reliability and infrastructure work is always in scope. See `docs/clean-dawn-handover.md`.
- **Environments** (Order 016): development, staging and production stay apart. Do not create demonstration or test stores in production. The stores now in production are development stores, not customers, except Picayune G Mart and any other legitimate business: their data is preserved, and no business is removed to avoid notifying it (Founder Executive Order 021). Nothing is removed except by `docs/clean-slate.md`.

## Pricing and billing

Official plans (#690): Free $0, Intelligent $69/month from the first paid period, Specialist $690/week per location (founder decision on #690, 16 Dec 2026; "per location" confirmed by Founder Executive Order 019, 17 Dec 2026 CT; see the plan table in `docs/production-configuration.md`). No plan can be ordered while early access is on (`EarlyAccess`, a code constant in `internal/domain/early_access.go`): new orders and checkouts are refused (`api/handlers/billing.go:103`), and Specialist also stays Coming soon (`SpecialistComingSoon`). Ending early access is conditionally authorized (Founder Executive Order 021, 18 Dec 2026): the switch, #1082, is merged only when the conditions in `docs/commercial-activation.md` are evidenced on #776. Specialist ordering needs its own authorization. The earlier launch offer is retired for new orders; existing purchases keep their terms. Invoicing and payment recording stay manual. Automated Stripe billing stays off until the founder authorizes it.

## Branches and PRs

- Branch names: `claude/<issue>-<slug>` or `chatgpt/<issue>-<slug>`.
- Keep PRs small: one issue, or one tightly related bundle. Put `Closes #N` in the description.
- Before pushing, merge or rebase the latest `main`. Never force-push a branch another agent pushed to.
- Never push to `main` directly. Merging to `main` deploys to production; only an authorized agent holding the LOCK merges a qualified PR (see Merging and deploying).
- Do not edit files another open PR is changing unless the change is needed; if it is, say so in both PRs.

## Checks before every push

```sh
gofmt -l .          # must print nothing
go vet ./...
go test -p 1 -race -count=1 ./...   # set TEST_DATABASE_URL to a disposable Postgres
```

CI runs the same checks plus all migrations. A red `main` blocks everyone: whoever broke it fixes it first.

## Migrations

- Name the files `YYYYMMDDHHMM_name` with the current 12-digit UTC timestamp (see `docs/migrations.md`). If two open PRs pick the same timestamp, the one merged second renames before merging.
- Always add the matching `.down.sql`. See `docs/migrations.md`.

## Repo docs

See [docs/README.md](docs/README.md) for the index of every document and which one is authoritative.
