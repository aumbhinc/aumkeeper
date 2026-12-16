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

Owner decision, 16 Dec 2026 (#690, #776): Fable is the engineering commander and the only merge executor.

- Fable merges an eligible PR without asking the founder. A PR is eligible once required CI passes, along with any security, financial integrity or other review gates that apply to it.
- After each merge, Fable checks that the production deploy succeeded (smoke check, #613) and rolls back if it failed.
- Every other session opens PRs and leaves the merge to Fable.

## Sessions and usage (Claude Pro)

- At most three sessions run: Commander (D01 storefront), Lane A (pickup and commerce) and Lane B (managed onboarding). Any other chat stays on standby until one of those finishes or needs replacing.
- Work on one claimed slice at a time. When it is verified, take the next eligible one without waiting for the founder. After the current queues, D06 and the first five paying businesses (C1) come first, then D02–D05b.
- Use the cheapest model that can do the job. Let CI verify instead of polling. Post one comment per finished or released slice.
- ChatGPT handles oversight, audits and strategic planning.
- Before usage runs out, push the WIP branch and post a `Released by` checkpoint.

## Pricing and billing

Official plans (#690): Free $0, Intelligent $69/month, Specialist $690/week. Invoicing and payment recording stay manual. Automated Stripe billing stays off until the founder authorizes it.

## Branches and PRs

- Branch names: `claude/<issue>-<slug>` or `chatgpt/<issue>-<slug>`.
- Keep PRs small: one issue, or one tightly related bundle. Put `Closes #N` in the description.
- Before pushing, merge or rebase the latest `main`. Never force-push a branch another agent pushed to.
- Never push to `main` directly. Merging to `main` deploys to production; only Fable merges (see Merge authority).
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
