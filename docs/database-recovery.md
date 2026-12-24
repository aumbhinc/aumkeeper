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
- **Fly is closing Dallas (`dfw`)** and moving it to Ashburn (`iad`). It announced this on 10 Dec 2026: apps start to move on 1 Feb 2027, and all moves should end by the end of March 2027 ([announcement](https://community.fly.io/t/2027-region-consolidation/29308)). New databases can no longer be made in `dfw`: the first full drill, on 24 Dec 2026, failed with `region dfw not found`. **In a real recovery, restore into `iad`.** Open regions: `fly platform regions`.
- Daily volume snapshots are on and kept 5 days. WAL backups are off, so up to about a day of data can be lost.

## Rehearsal commands

**Proved on 24 Dec 2026** with a fresh production snapshot, through the workflow below ([run](https://github.com/aumbhinc/aumkeeper/actions/runs/51509181498), evidence on #46): restored into `iad`, readable about 37 seconds after the restore started, every total and check matched, and the copy was destroyed. That is the database only, at that day's size; a real recovery also takes the decisions and checks under "Actual incident". Step 3 creates a billed app holding **real customer data**; remove it in step 7. Never run `fly postgres attach` or change the web app's `DATABASE_URL` during a rehearsal.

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
   fly postgres create --name aumkeeper-db-drill --org personal --region iad \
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

## Running the drill from GitHub (#46)

The workflow **Restore drill (manual)** (`.github/workflows/restore-drill.yml`) runs steps 1 to 4 and 7 above without anyone typing commands. It never runs steps 5 or 6. The founder sets it up and starts it:

1. **Protect the token's place first.** GitHub, Settings, Environments, New environment, named exactly `restore-drill`:
   - Required reviewers: yourself. "Prevent self-review" **off**, or nobody can approve your own run.
   - "Allow administrators to bypass" **off**.
   - Deployment branches: "Selected branches and tags", and add `main` only.
2. **Make a short-lived token.** `fly tokens create org -o personal -x 4h -n restore-drill`, and copy the whole line, starting with `FlyV1`. Without a terminal, use the Tokens page of the Fly dashboard; if it offers no short expiry, stop and ask. A full run creates an app, so it needs an organization token. Such a token can manage every app in the organization, production included, which is why it lives for hours.
3. In that environment, add it as the secret `FLY_RESTORE_DRILL_TOKEN`. Never put it in a chat, an issue or a file.
4. Run the workflow from branch `main` in **check** mode, and approve it after confirming that it says `main`. It creates nothing. It proves the token and the connection work, and shows the latest snapshots. Agents never approve a run.
5. With no deploy running and at a quiet time for the shops, run it in **full** mode with the confirm text `restore aumkeeper-db-drill`, and approve again. It takes a fresh snapshot, restores it into the separate app `aumkeeper-db-drill`, compares the totals, checks the copy (below) and destroys it. Don't cancel it. The backup is verified only if the run is green.
6. **Whatever the run says, look at the app list** in the Fly dashboard. `aumkeeper-db-drill` must be gone. If it is there, delete that app only: it holds real customer data.
7. Revoke the token (`fly tokens list -o personal`, then `fly tokens revoke <id>`, or the dashboard's Tokens page) and delete the GitHub secret.

The repository is public, so its Actions logs and job summaries can be read by anyone. The workflow therefore prints no totals: each is shown as "same", "between" or "FAIL" (#1041). Production is read just before the snapshot and again just after it, and every total of the copy must lie between the two readings: an exact match when nothing changed. A busy shop can turn a good run red; run it again at a quiet time. It prints nothing that the database machine says, and of a failed restore only `flyctl`'s own `Error` lines. The first checks and the snapshot request do show `flyctl`'s error messages, which name apps and volumes but hold no customer data. A job summary must never print production data.

**What it checks on the copy** besides the totals (#1411): columns, constraints, indexes and migrations equal to production's; every index usable and every constraint checked; every journal balanced; and **tenant isolation**: no record of one business points at a record of another, over every pair of tables linked by a foreign key. A table without `workspace_id`, such as order lines, payroll lines, stock count lines and time entries, belongs to the business of the record it hangs on. Check mode runs the same checks on production first and is red if one fails.

It does not cover ids kept without a foreign key (`audit_events.subject_id`, `customer_merges.merged_customer_id`, `stock_receipts.pack_id`, `stock_count_lines.last_movement_id`, `accounting_opening_drafts.journal_id`), rows that belong to no business (old staff records without `workspace_id`), or files outside the database. It never starts the app on the copy, because a running app would send the emails queued in it. **Before a restored database serves customers**, a person who didn't restore it also signs in as two businesses and confirms that neither sees the other's products, orders or customers.

It refuses to start if `aumkeeper-db-drill` already exists, prints no totals, keeps the new cluster's password out of the log, and destroys the copy even when an earlier step fails. If the summary says the drill app still exists, destroy it by hand at once: it holds real customer data. `TestRestoreDrillWorkflowStaysSafe` in `db/` fails if a later edit loosens any of these rules.

What the workflow relies on, proved against production on 24 Dec 2026: the JSON field names that `fly apps list`, `fly volumes list` and `fly volumes snapshots list` print, and that a `fly ssh console` session on a `postgres-flex` machine can see `OPERATOR_PASSWORD` and reach Postgres on `localhost:5433`. Check mode tests all of these except the restore itself.

## Actual incident

Stop affected writes as appropriate, preserve evidence, notify the owner, identify the last trustworthy recovery point, restore separately, validate, and obtain explicit approval before switching production traffic. Assess transactions after the recovery point and reconcile them. Never overwrite the original database or blindly roll back schema migrations.

## Reopening after a restore: safe restart sequence (#548)

`TestRestoreDrill` (`internal/pickupmail/restore_drill_test.go`) rehearses this on every CI run with synthetic data. It dumps with `pg_dump`, restores into an isolated database and restarts the email worker against a fake provider. It proves four things:

- data matches the moment of the backup;
- queued emails are sent once;
- emails that were sent, or whose outcome is unknown, are not sent again;
- no order or stock change is replayed.

It also proves that an interruption before commit leaves nothing behind, and that a shopper retrying a committed checkout gets the same order.

`TestInterruptedSaleAndMailRetry` (`internal/pickupmail/interrupt_retry_test.go`) covers interruptions without a restore, against a control business that runs the same sales uninterrupted:

- A counter sale or online checkout that fails before commit (at the journal, at the email outbox, at `COMMIT` itself, or because its request was cancelled) keeps no order, stock movement, invoice, payment, journal, customer, pickup task or queued email.
- A committed sale submitted again with the same form token, including several submits at once, is placed once: one order, one stock movement per product, one journal and one queued email per event.
- An email the provider accepted but the worker could not record as sent is never sent again automatically. AumKeeper gives the provider no idempotency key, so the email is left `failed` with reason `unconfirmed` for a person. An email never attempted is sent once after the worker restarts. A rejected email is not retried, and a deferred one stops after six attempts.

The drill takes its before-backup snapshot with the email worker stopped. The worker is not limited to one business: each run sends every business's due email. While it runs, the queue changes between the snapshot and the dump, and the exact comparison stops meaning anything. Use the same rule in a real rehearsal: record the step 2 totals while nothing is writing, or compare against the snapshot's own point in time.

Use `pg_dump` and `pg_restore` from the same major version as the server. A newer `pg_restore` writes settings an older server rejects, and an older `pg_dump` refuses to dump a newer server. CI runs Postgres 18, like production, so the drill uses the same 18 tools a logical dump of production needs.

**Owner:** the owner decides when to reopen. Engineering prepares the restored copy and the evidence.

**Withhold traffic** (keep the app scaled to 0, or keep `DATABASE_URL` on the old database) until all of these hold:

1. The totals query in step 2 above matches the evidence from the backup point, and `unbalanced_cents` is 0 or empty.
2. `SELECT max(version) FROM schema_migrations` matches the code you will run. Otherwise, deploy the matching release first.
3. Work recorded after the backup point is listed: card payments in Stripe, in-person payments, and orders customers were told about. Each needs a person to re-enter it or reconcile it. Nothing is replayed automatically.
4. Pickup emails left in `failed` with reason `unconfirmed` have been checked by a person. Re-send one from the order page only if the customer did not get it.

**Restart in this order:**

1. Point one machine at the restored database with `fly scale count 1`, and check `/readyz`.
2. Watch `fly logs` for one minute. The email worker sends only emails that were queued and are still fresh. Emails older than `repository.PickupMailMaxAge` expire instead of going out late.
3. Sign in with a test account, open the dashboard and one order, then scale back to 2 machines.
4. Tell affected businesses what to re-enter, using the templates in `docs/incident-playbook.md`.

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
