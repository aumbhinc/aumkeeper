# Database backup and recovery — AumKeeper 100

Refs #46 and #145. Proposed RPO 24 hours, RTO 4 hours; owner approval and measured evidence required.

## Discover and verify backups

Run `fly status -a aumkeeper-icy-smoke-5765` and `fly apps list`. Identify the actual PostgreSQL service in the Fly dashboard (managed or self-managed); do not assume the web app is the database. Confirm daily backup schedule, latest successful backup timestamp, retention, encryption and restore permissions in the database provider console. Record metadata only, never credentials or customer records in GitHub.

## Isolated restore rehearsal

1. Owner authorizes a scratch database with no production traffic, outbound email, payment credentials or public access. Restrict access to the recovery operator.
2. Use the identified provider's supported restore-to-new-instance workflow. Never restore over the source. Record backup timestamp, start/end times and restored instance identity.
3. Verify restored schema/migration version, table counts and representative tenant-scoped totals for products, inventory, customers, orders, invoices, payments, staff and accounting. Compare against evidence from the same backup point, not a moving production database. Verify constraints and representative relationships. Record discrepancies without exposing personal data.
4. Connect an isolated app instance using separate credentials and disabled external side effects. Verify sign-in using controlled test accounts, tenant isolation and representative read workflows. Do not run destructive integration tests on restored customer data.
5. Calculate observed recovery duration and backup age at the simulated incident. Compare with approved targets. Document failures and corrective actions.
6. Owner authorizes scratch resource removal after evidence is captured; confirm removal and credential revocation.

## What production runs (checked 2026-12-10)

- Database app `aumkeeper-db`: **unmanaged** Fly Postgres (`flyio/postgres-flex:18.1`), one machine in `dfw` with one encrypted 1 GB volume. Fly does not support or operate it.
- Daily volume snapshots are on and kept 5 days. WAL backups are off, so up to about a day of data can be lost.

## Rehearsal commands

Not yet run against production snapshots. Step 3 creates a billed app holding **real customer data**; remove it in step 7. Never run `fly postgres attach` or change the web app's `DATABASE_URL` during a rehearsal.

1. Find the volume ID (`vol_...`), take a fresh snapshot, then wait until the list shows it as `created`:

   ```sh
   fly volumes list -a aumkeeper-db
   fly volumes snapshots create <vol_...> -a aumkeeper-db
   fly volumes snapshots list <vol_...> -a aumkeeper-db
   ```

2. Right away, record the totals on production. Run `fly postgres connect -a aumkeeper-db`, find the app's database with `\l`, switch to it with `\c <name>`, and run this read-only query (counts and sums only):

   ```sql
   SELECT (SELECT max(version) FROM schema_migrations) AS migration,
          (SELECT count(*) FROM workspaces) AS workspaces,
          (SELECT count(*) FROM users) AS users,
          (SELECT count(*) FROM products) AS products,
          (SELECT sum(stock_quantity) FROM products) AS stock,
          (SELECT count(*) FROM customers) AS customers,
          (SELECT count(*) FROM orders) AS orders,
          (SELECT sum(amount) FROM invoices) AS invoiced,
          (SELECT sum(amount) FROM invoice_payments) AS collected,
          (SELECT count(*) FROM staff) AS staff,
          (SELECT sum(debit_cents) - sum(credit_cents) FROM accounting_lines) AS unbalanced_cents;
   ```

3. Restore the snapshot into a new, separate app, and note the start time. Save the printed password outside this repository.

   ```sh
   fly postgres create --name aumkeeper-db-drill --org personal --region dfw \
     --image-ref flyio/postgres-flex:18.1 --snapshot-id <vs_...> \
     --volume-size 1 --initial-cluster-size 1 \
     --vm-cpu-kind shared --vm-cpus 1 --vm-memory 1024
   ```

4. Run `fly postgres connect -a aumkeeper-db-drill`, switch to the same database and run the query from step 2. The results should match, apart from activity between the snapshot and the query. `unbalanced_cents` should be 0 or empty. Note the end time. Fly's documentation does not say how passwords carry over to a restored copy; if you cannot connect, record that, because it matters in a real recovery.

5. Rehearse a schema rollback, **on the drill copy only**. `\i` in [migrations.md](migrations.md) reads files from the database machine, so paste the down file's SQL instead. For `000051_task_issues`:

   ```sql
   BEGIN;
   DROP TABLE IF EXISTS task_issues;
   DELETE FROM schema_migrations WHERE version = '000051_task_issues';
   COMMIT;
   ```

   If a newer migration exists, undo it first. This discards the copy's task issues, which is the data loss a real rollback would cause.

6. Optional, and it **does change production**: rehearse a code rollback at a quiet time. `fly releases -a aumkeeper-icy-smoke-5765 --image` lists images; `fly deploy -a aumkeeper-icy-smoke-5765 --image <previous>` rolls back, and the same command with the current image returns. Do not merge to `main` meanwhile, since that deploys.

7. Remove the copy and confirm it is gone. Check the name before confirming:

   ```sh
   fly apps destroy aumkeeper-db-drill
   fly apps list
   ```

## Actual incident

Stop affected writes as appropriate, preserve evidence, notify the owner, identify the last trustworthy recovery point, restore separately, validate, and obtain explicit approval before switching production traffic. Assess transactions after the recovery point and reconcile them. Never overwrite the original database or blindly roll back schema migrations.

## Evidence template

- Database service/type and backup schedule:
- Latest successful backup UTC / retention:
- Scratch restore identifier (nonsecret):
- Restore start/end UTC / observed duration:
- Simulated incident UTC / recovery point / observed data loss window:
- Schema, counts, financial reconciliation and tenant checks:
- Scratch cleanup confirmation:
- Operator and owner approval:

Issue #46 closes only after daily backups are confirmed, an isolated restore succeeds, and evidence is recorded. This runbook alone is not proof of recoverability.
