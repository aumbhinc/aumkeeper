# Database migrations: deploys and rollback

Tracking: #155.

## Deploy flow

The deploy order (staging first, then production, and when staging is skipped) is described in [docs/staging.md](staging.md); the smoke check is in [docs/deploy-smoke.md](deploy-smoke.md). Migrations run at startup on whichever app is deploying.

## How migrations run

- Every app machine calls `db.Migrate` after it first reaches Postgres (`cmd/myapp/main.go`).
- `db.Migrate` holds a Postgres advisory lock (`pg_advisory_lock(727001)`) for the whole run, so when several machines start together only one applies migrations; the others wait, then find nothing left to do.
- Each `YYYYMMDDHHMM_name.up.sql` file runs in its own transaction together with its row in `schema_migrations`. A failing file is rolled back completely and the machine retries with backoff while it keeps serving the "unavailable" routes, so a bad migration never leaves a half-applied schema.
- A migration statement waits at most 5 seconds for a lock (`lock_timeout`, `migrateLockTimeout` in `db/migrate.go`). Without this, an `ALTER TABLE` waiting behind a long report or a stuck session would make every later query on that table wait too (#1443). When it gives up, the file is rolled back and retried as above (`SQLSTATE 55P03` in the log). The wait for the advisory lock is not limited by it. Don't change `lock_timeout` inside a migration.
  - Locks a migration has already taken are held until its file finishes, so keep each file short and touch as few big tables as possible.
  - `/healthz` stays up while a machine retries, so a deploy continues, but `/readyz` answers 503. If the lock is not freed quickly, the smoke check fails and, because the deploy added a migration, it is not rolled back automatically. Look for the oldest open transactions with `SELECT pid, state, xact_start, query FROM pg_stat_activity WHERE xact_start IS NOT NULL ORDER BY xact_start`, end the one holding the table (`SELECT pg_terminate_backend(pid)`), and the next retry applies the migration.
- `*.down.sql` files are not embedded in the binary. They are applied by hand only.

## Writing a migration

1. Name the files with the 12-digit UTC timestamp of when you create them, `YYYYMMDDHHMM_name.up.sql` and `YYYYMMDDHHMM_name.down.sql` (for example `202612180200_storefront_domains`). Files `000001` to `000058` use an older 6-digit sequence and are never renamed; they sort before every timestamped file, and `db.Migrate` applies files in name order (`db/migrate.go`). Do not add new 6-digit files.
2. Make the change backward compatible with the release before it, because old and new machines overlap during a deploy: add columns as nullable or with defaults, and remove a column only in a release after the code stops reading it.
3. Avoid long locks on big tables (for example rewriting a column type). Split those into add column, backfill, then switch.
4. Do not use `CREATE INDEX CONCURRENTLY`; it cannot run inside the migration transaction.
5. Run `go test ./db/...` with `TEST_DATABASE_URL` set before merging.

## Before a deploy that includes a migration

1. Take a backup, or confirm a recent one exists, using the method chosen in #46.
2. Note the current release: `fly releases` so you can roll the code back.

## Rolling back

After every production deploy a smoke check runs, and a failed deploy is rolled back automatically **only when it added no migration** ([docs/deploy-smoke.md](deploy-smoke.md)). A deploy that added a migration and then failed is left for a person to decide with the steps below; the alert email says so.

**The migration failed.** Nothing was applied. The app keeps answering `/healthz` and shows "unavailable" pages. Fix forward: ship a corrected migration with the same file name, or roll back the code with `fly deploy --image <previous image>`.

**The migration succeeded but the release is bad.** Prefer rolling back only the code: the previous release must work with the new schema (step 2 above). Then fix forward with a new migration.

**The release added a role (accountants, #1537).** A release from before accountants reads the role as a member, who can sell and see customers and the staff list. So:

- Invite no accountant until every machine runs the release that added them. The deploy log shows each machine in a good state.
- Once an accountant has been invited, do not roll back to a release from before #1537. Remove the accountants first (Team), or fix forward.

From that release on, a role the code doesn't know opens nothing (`roleMayOpen`), so the next new role has neither problem.

**Order lines count cases (`purchase_order_lines.pack_units`, #1743).** A release from before this column would receive 2 cases of 12 as 2 units, at a case's cost each. So:

- No case line is made until every machine runs the release that added the column. That release refuses a form that sends one.
- Once any line has `pack_units` above 1, do not roll the code back to a release from before #1743: fix forward. The down file refuses to run then, but nothing stops a code rollback.

**The schema change itself must be undone.**

1. Scale to the old release first so no machine runs code that needs the new schema.
2. Connect to the production database with `psql`.
3. In one transaction, run the matching `.down.sql` and delete its row:

   ```sql
   BEGIN;
   \i db/migrations/000033_online_catalog.down.sql
   DELETE FROM schema_migrations WHERE version = '000033_online_catalog';
   COMMIT;
   ```

4. Undo newest first, one version at a time.
5. If a down file would drop data that customers entered after the deploy, restore from the backup instead and tell affected businesses.

Rehearse a rollback as described in [docs/staging.md](staging.md) (Owner setup step 9), or on a restored copy during the launch rehearsal (#47).

## Rollout for public pickup details

Migration `202612140600_storefront_pickup_details` lets storefronts that are already live keep taking pickup orders while owners fill in a public pickup address. Private stores need an address before going live for pickup. A store leaves the compatibility path when the owner adds an address or makes it private. The public fields start blank and are managed under **Online store**.

New orders retain the public pickup details that applied at checkout. Older orders have no snapshot to backfill. For a location change after an order is placed, use **Email a pickup correction** in the pickup queue. This preserves the original details in the order history.

Prefer rolling back the application while keeping the additive schema if this release has a problem. Running the down migration drops public pickup fields, uploaded branding, and saved pickup snapshots. Keep a backup before applying it.
