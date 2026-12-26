# Working in this repo (AI agents and people)

Claude owns all engineering on AumKeeper (owner decision, 14 Dec 2026). Several Claude sessions may run at once, so these rules still apply between them. Read them before starting any task.

## Claim before you start

1. Pick an open issue. Skip it if a comment already claims it or an open PR references it.
2. Comment on the issue: `Claimed by <agent> (branch <name>)`, before writing code.
3. If you stop without finishing, comment `Released by <agent>` with what is done and what is left.
4. One agent per issue. To help on a claimed issue, comment there instead of opening a parallel PR.

## Atomic claims and the LOCK (Operation Zero Waste, 20 Dec 2026)

The founder is not the coordination mechanism. Comments alone race: two sessions can post the same claim a minute apart. So:

1. **Check before building.** Run `scripts/aumclaim status`, then search open issues, open PRs and the latest #776 comments for the problem. If someone owns it, review or assist there; never build a second implementation.
2. **Claim atomically.** `export AUM_SESSION="<your session name>"`, then `scripts/aumclaim claim <issue> "<what>"`. GitHub refuses a label that already exists, so only one session gets the `claim:<issue>` label; the loser is told who owns it. Then post the usual `Claimed by` comment. `scripts/aumclaim release <issue>` when done or released.
3. **One owner per customer problem.** One implementation owner; other sessions review, test or assist under that owner.
4. **The LOCK is the `lock:deploy` label.** `scripts/aumclaim lock "<PRs and heads>"` before merging, and post `LOCK` on #776 as before. A LOCK covers the PRs named when it was taken plus their production check; anything else waits for the next LOCK. While holding it, `scripts/aumclaim renew "<state>"` at least every 20 minutes with a #776 checkpoint (merged, deploying, verifying). `scripts/aumclaim unlock` right after the production check, then post `UNLOCK`.
5. **Stale LOCK recovery.** A LOCK not renewed for 30 minutes is stale. Ask its holder on #776 and wait 10 minutes. Then `scripts/aumclaim take-stale "<reason>"` takes it, but only if no CI or deploy run on `main` is in progress, so an active deployment is never interrupted. Post the holder's unfinished production check (or that it is still owed), what you took over and why.

## Overlap and lifeline partners (Operation Aum Lifeline)

Founder Executive Order, 20 Dec 2026, recorded on #776.

- **Check for overlap before you build.** Before claiming, search open issues, open PRs and recent #776 comments for the same or similar work. Sessions do not share memory, so GitHub is the only place overlap shows up.
- **When two sessions overlap, comment on the issue right away.** Compare what each has: findings, branches, blockers. Choose the stronger implementation as the base, name one **primary owner**, and split what is left (implementation, tests, docs). Consolidate into one PR. Do not discard working code without looking at it first; close the other PR with a link to the one you kept.
- **Lifeline partners.** Sessions that consolidate work become lifeline partners. They help each other with blockers, tests and handovers. When one partner runs out of usage or becomes unavailable, the other continues from the `Released by` checkpoint, inside the scope that was already authorized. Every session therefore keeps its branch pushed and its checkpoint current.
- **Partners do not replace independent review.** A lifeline partner who wrote or co-wrote a PR cannot be its independent reviewer.
- **Move on right away.** After you finish an issue or hand it off for review, claim the next highest-priority unclaimed issue, respecting dependencies and authorized scope. You do not need to wait for the founder.
- **Record on the issue:** lifeline partner, primary owner, supporting responsibilities, what was consolidated and which blockers were resolved, completion evidence, and the next assigned operation.
- Partners are collaborators, not commanders. Merge authority, the LOCK, CI gates, founder-only decisions and the no-extra-spending rule all stay as written in this file.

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
go test -p 1 -race -count=1 -timeout 20m ./...   # set TEST_DATABASE_URL to a disposable Postgres
```

CI runs the same checks plus all migrations. A red `main` blocks everyone: whoever broke it fixes it first.

## Migrations

- Name the files `YYYYMMDDHHMM_name` with the current 12-digit UTC timestamp (see `docs/migrations.md`). If two open PRs pick the same timestamp, the one merged second renames before merging.
- Always add the matching `.down.sql`. See `docs/migrations.md`.

## Customer-facing work (lessons from Operation Jared, #1198)

Each rule below comes from a mistake made on 20 Dec 2026. The full record, including what was delivered and the limits met, is the founding entry of [docs/big-cat-history.md](docs/big-cat-history.md); start there.

- **Tell a customer only what is deployed.** Instructions, emails and page text describe the production code as it is now, never an open PR. Check the page they will see first. For a store, run `scripts/storefront-acceptance.sh` ([docs/deploy-smoke.md](docs/deploy-smoke.md), "Checking a customer's store"). *Why:* a checkpoint told the first user to add a pickup address and tick Pickup, and two open PRs made that wrong within 30 minutes.
- **One voice per customer.** One session owns each customer's status comment (first user: #1198). Founder and customer instructions come only from it. If you find a better path, post it there; don't post a parallel set of steps. *Why:* three sessions posted different steps for the first user within an hour.
- **Don't hard-code a name that is changing.** Before customer text names a button, label or step, check whether an open PR renames it. If one does, word the text so it reads right either way. *Why:* the branded 404 page (#1208) told owners to tap *Put my store live*, a button #1207 renames to *Go online*.
- **One merge executor per train.** When several sessions are delivering one customer outcome, name one LOCK holder for the whole train on #776. The others review. Before taking the LOCK, re-read the last #776 comments. *Why:* three sessions tried to merge #1202 within six minutes.
- **Delivered means verified by a customer-eye check,** not merged or deployed: the public page signed out, the action a customer takes, and what the owner receives. Report SKIPs and limits plainly.
- **Trial-merge before reviewing a stacked or parallel PR.** Merge it onto current `main` locally and read the semantic conflicts, not only the textual ones. *Why:* #1207 and #1202 both changed the catalog query; a naive resolution scans NULL prices into an int and breaks the whole store page.

## Repo docs

See [docs/README.md](docs/README.md) for the index of every document and which one is authoritative.
