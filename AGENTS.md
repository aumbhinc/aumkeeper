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

Owner decision, 16 Dec 2026 (#690, #776): Fable is the engineering commander and the usual merge executor.

- The merge executor merges an eligible PR without asking the founder. A PR is eligible once required CI passes, along with any security, financial integrity or other review gates that apply to it. Failing checks are fixed, never bypassed; branch protection stays on.
- After each merge, the merge executor checks that the production deploy succeeded (smoke check, #613) and rolls back if it failed.
- **Acting commander** (founder amendment, 16 Dec 2026, #776): while Fable is unavailable, one qualified engineering session may claim acting command by posting on #776. It then holds the same merge, integration and deployment authority under the same gates. Only one acting commander at a time; the authority ends when the founder revokes it or it is handed off explicitly on #776.
- The founder's own session may also merge and deploy its work when all required gates pass (16 Dec 2026).
- Every other session opens PRs and leaves the merge to the merge executor.
- Log each merge, CI result and production check on #776.

## Sessions and usage (Claude Pro)

- At most three sessions run: Unit 01 Commander / Aum Alive (D01, pickup and onboarding queues), Unit 02 Aum Create (Store Studio, website creation) and Unit 03 Aum Agent (#651). Any other chat stays on standby until one of those finishes or needs replacing.
- Work on one claimed slice at a time. When it is verified, take the next eligible one without waiting for the founder. D06 and the first five paying businesses (C1) come first.
- Use the cheapest model that can do the job. Let CI verify instead of polling. Post one comment per finished or released slice.
- ChatGPT handles oversight, audits and strategic planning.
- Before usage runs out, push the WIP branch and post a `Released by` checkpoint.

## Pricing and billing

Official plans (#690): Free $0, Intelligent $69/month from the first paid period, Specialist $690/week. The earlier launch offer is retired for new orders; existing purchases keep their terms. Invoicing and payment recording stay manual. Automated Stripe billing stays off until the founder authorizes it.

## Branches and PRs

- Branch names: `claude/<issue>-<slug>` or `chatgpt/<issue>-<slug>`.
- Keep PRs small: one issue, or one tightly related bundle. Put `Closes #N` in the description.
- Before pushing, merge or rebase the latest `main`. Never force-push a branch another agent pushed to.
- Never push to `main` directly. Merging to `main` deploys to production; only the merge executor merges (see Merge authority).
- Do not edit files another open PR is changing unless the change is needed; if it is, say so in both PRs.

## Checks before every push

```sh
gofmt -l .          # must print nothing
go vet ./...
go test -race -count=1 ./...   # set TEST_DATABASE_URL to a disposable Postgres
```

CI runs the same checks plus all migrations. A red `main` blocks everyone: whoever broke it fixes it first.

## Migrations

- Take the next free number. If two open PRs pick the same number, the one merged second renumbers before merging.
- Always add the matching `.down.sql`. See `docs/migrations.md`.

## Repo docs

- `docs/design-directive.md`: UI rules
- `docs/color.md`: color tokens and rules
- `docs/type-and-layout.md`: fonts, type scale, spacing, touch targets, icons, motion
- `docs/tenant-isolation-audit.md`: authorization release matrix
- `docs/feedback-loop.md`: weekly feedback routine
- `docs/migrations.md`: deploys and rollback
