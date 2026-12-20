# Working in this repo (AI agents and people)

Claude owns all engineering on AumKeeper (owner decision, 14 Dec 2026). Several Claude sessions may run at once, so these rules still apply between them. Read them before starting any task.

## Claim before you start

1. Pick an open issue. Skip it if a comment already claims it or an open PR references it.
2. Comment on the issue: `Claimed by <agent> (branch <name>)`, before writing code.
3. If you stop without finishing, comment `Released by <agent>` with what is done and what is left.
4. One agent per issue. To help on a claimed issue, comment there instead of opening a parallel PR.

## Default ownership

Claude is the default owner of every engineering area, including the tenant isolation audit (#140) and the commerce epic (#107, #109–#122), which ChatGPT owned before. ChatGPT's earlier claims were released on 14 Dec 2026. Its `chatgpt/*` branches stay as they are: review one before reusing it, and never push to it.

The owner (aumbhinc) can reassign anything. Owner-action issues are decided by the owner, not by agents.

## Merge authority

Owner decision, 16 Dec 2026 (#690, #776): Fable is the engineering commander. Since the Merge Authority Amendment below (18 Dec 2026), Fable keeps overall command and coordination but no longer has exclusive merge authority.

- **Merge Authority Amendment** (founder, 18 Dec 2026, 14:33 CT, recorded on #776; effective on the founder's communication). Fable, Claude Pro, Opus and Duet are each authorized to merge qualified pull requests, on these conditions:
  - Only one session holds the merge-and-deploy LOCK at any given time.
  - All required CI checks must pass.
  - Independent review is mandatory: a session other than the PR's author reviews it at its exact head.
  - Production health is verified after the deploy.
  - The LOCK is released immediately after that verification.
  - Financial, destructive and commercially sensitive changes stay subject to the existing founder approval requirements.

  "Merge executor" below means whichever of these sessions holds the LOCK.

- The merge executor merges an eligible PR without asking the founder. A PR is eligible once required CI passes, along with any security, financial integrity or other review gates that apply to it. Failing checks are fixed, never bypassed; branch protection stays on.
- After each merge, the merge executor checks that the production deploy succeeded (smoke check, #613) and rolls back if it failed.
- **Acting commander** (founder amendment, 16 Dec 2026, #776): while Fable is unavailable, one qualified engineering session may claim acting command by posting on #776. It then holds the same merge, integration and deployment authority under the same gates. Only one acting commander at a time; the authority ends when the founder revokes it or it is handed off explicitly on #776.
- The founder's own session may also merge and deploy its work when all required gates pass (16 Dec 2026).
- **Custom domains (D08, Operation Aum Domain)** (Founder Executive Orders 018 and 019, 17 Dec 2026): the Claude Pro session holds independent engineering, integration and deployment authority for the custom domain work only (epic #1061), under the same gates, until that work is finished, blocked or handed back on #776. Fable commands everything else. Neither changes the other's work or starts a conflicting deploy.
- **One lock** (Founder Executive Order 019, recorded on #776, 05:07Z 18 Dec 2026). Only one session integrates and deploys at a time. Post `LOCK` on #776 before a merge to `main` and `UNLOCK` when the production check is logged.
- Any other session opens PRs and leaves the merge to a session with merge authority.
- Log each merge, CI result and production check on #776.

## Sessions and usage (Claude Pro)

- At most three sessions run: Unit 01 Commander / Aum Alive (D01, pickup and onboarding queues), Unit 02 Aum Create (Store Studio, website creation) and Unit 03 Aum Agent (#651). Any other chat stays on standby until one of those finishes or needs replacing.
- Work on one claimed slice at a time. When it is verified, take the next eligible one without waiting for the founder. D06 and the first five paying businesses (C1) come first.
- Use the cheapest model that can do the job. Let CI verify instead of polling. Post one comment per finished or released slice.
- ChatGPT handles oversight, audits and strategic planning.
- Before usage runs out, push the WIP branch and post a `Released by` checkpoint.
- **From the handover on** (Founder Executive Order 016, #1048): Session 0 is the handover, Session 1 is Product Command, and from Session 2 on each session works one identified issue. New work starts from a real user's problem, a problem observed at a business or a verified defect, filed with the feedback form; security, reliability and infrastructure work is always in scope. See `docs/clean-dawn-handover.md`.
- **Environments** (Order 016): development, staging and production stay apart. Do not create demonstration or test stores in production. The stores now in production are development stores, not customers, except Picayune G Mart and any other legitimate business: their data is preserved, and no business is removed to avoid notifying it (Founder Executive Order 021). Nothing is removed except by `docs/clean-slate.md`.

## Pricing and billing

Official plans (#690): Free $0, Intelligent $69/month from the first paid period, Specialist $690/week per location (founder decision on #690, 16 Dec 2026; "per location" confirmed by Founder Executive Order 019, 17 Dec 2026 CT; see the plan table in `docs/production-configuration.md`). No plan can be ordered while early access is on (`EarlyAccess`, a code constant in `internal/domain/early_access.go`): new orders and checkouts are refused (`api/handlers/billing.go:103`), and Specialist also stays Coming soon (`SpecialistComingSoon`). Ending early access is conditionally authorized (Founder Executive Order 021, 18 Dec 2026): the switch, #1082, is merged only when the conditions in `docs/commercial-activation.md` are evidenced on #776. Specialist ordering needs its own authorization. The earlier launch offer is retired for new orders; existing purchases keep their terms. Invoicing and payment recording stay manual. Automated Stripe billing stays off until the founder authorizes it.

## Branches and PRs

- Branch names: `claude/<issue>-<slug>` or `chatgpt/<issue>-<slug>`.
- Keep PRs small: one issue, or one tightly related bundle. Put `Closes #N` in the description.
- Before pushing, merge or rebase the latest `main`. Never force-push a branch another agent pushed to.
- Never push to `main` directly. Merging to `main` deploys to production; only a session with merge authority that holds the LOCK merges (see Merge authority).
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

## Claims, the LOCK and stale locks (Operation Zero Waste)

Founder directive, 20 Dec 2026. The founder is not the coordination mechanism; these rules are.

- **Check before you build.** Read open issues and their claims, open PRs (`gh api "repos/aumbhinc/aumkeeper/pulls?state=open"`) and the last 20 comments on #776.
- **Earliest claim wins.** After posting `Claimed by` on an issue, or `LOCK` on #776, re-read the comments. The earliest claim or LOCK posted after the last release is the owner. Any later claimant posts `Withdrawn by <agent>: <owner> holds it` and stops at once. GitHub's comment timestamps are the tie-break, so no other tooling is needed. Others may review or assist, but they don't implement in parallel.
- **A LOCK covers one merge, or one already green and reviewed batch, plus its production check.** Post `UNLOCK` as soon as the check is logged. Don't hold the LOCK while you wait for a review, a rebase or CI. A train keeps its order through a queue posted on #776, not by holding the LOCK.
- **Checkpoint.** If a LOCK lasts more than 20 minutes, the holder posts one line on #776: what is running and when it should finish.
- **Stale LOCK.** A LOCK is stale when 30 minutes have passed since its last post or checkpoint and no run on `main` is queued or in progress (`gh api "repos/aumbhinc/aumkeeper/actions/runs?branch=main&status=in_progress"`, then `status=queued`). Another session with merge authority posts `STALE LOCK? <holder>: please UNLOCK or checkpoint` and waits 10 minutes. If there is no answer and still no run on `main`, it posts `LOCK RECOVERED from <holder>` with that evidence, and only then may take the LOCK. Never cancel, re-run or interrupt a deploy to recover a LOCK.

## Repo docs

See [docs/README.md](docs/README.md) for the index of every document and which one is authoritative.
