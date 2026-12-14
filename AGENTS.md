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

## Branches and PRs

- Branch names: `claude/<issue>-<slug>` or `chatgpt/<issue>-<slug>`.
- Keep PRs small: one issue, or one tightly related bundle. Put `Closes #N` in the description.
- Before pushing, merge or rebase the latest `main`. Never force-push a branch another agent pushed to.
- Never push to `main` directly. Merging to `main` deploys to production; only the owner merges.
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
