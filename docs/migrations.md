# Database migrations: deploys and rollback

Tracking: #155.

## Deploy flow

Every merge to `main` deploys to **staging** first: its own app and database, with migrations applied at startup and the smoke check run. **Production** deploys only after staging passes. Until staging is set up (`STAGING_ENABLED`), production deploys directly. See [docs/staging.md](staging.md) and [docs/deploy-smoke.md](deploy-smoke.md).

## How migrations run

- Every app machine calls `db.Migrate` after it first reaches Postgres (`cmd/myapp/main.go`).
- `db.Migrate` holds a Postgres advisory lock (`pg_advisory_lock(727001)`) for the whole run, so when several machines start together only one applies migrations; the others wait, then find nothing left to do.
- Each `NNNNNN_name.up.sql` file runs in its own transaction together with its row in `schema_migrations`. A failing file is rolled back completely and the machine retries with backoff while it keeps serving the "unavailable" routes, so a bad migration never leaves a half-applied schema.
- `*.down.sql` files are not embedded in the binary. They are applied by hand only.

## Writing a migration

1. Add the next number as both `NNNNNN_name.up.sql` and `NNNNNN_name.down.sql`.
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

Rehearse one rollback on staging (`Staging deploy (manual)` with drill on, docs/staging.md) or a restored copy during the launch rehearsal (#47).

## Rollout for public pickup details

Migration `202612140600_storefront_pickup_details` lets storefronts that are already live keep taking pickup orders while owners fill in a public pickup address. Private stores need an address before going live for pickup. A store leaves the compatibility path when the owner adds an address or makes it private. The public fields start blank and are managed under **Online store**.

New orders retain the public pickup details that applied at checkout. Older orders have no snapshot to backfill. For a location change after an order is placed, use **Email a pickup correction** in the pickup queue. This preserves the original details in the order history.

Prefer rolling back the application while keeping the additive schema if this release has a problem. Running the down migration drops public pickup fields, uploaded branding, and saved pickup snapshots. Keep a backup before applying it.
