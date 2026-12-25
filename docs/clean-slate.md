# Clean slate: removing development, demonstration and test stores

Tracking: #1048. Script: `db/maintenance/clean_slate_inventory.sql`. Test of the script: `db/clean_slate_inventory_test.go`.

The founder's target is to remove every development, demonstration and test store with the platform untouched.

**Founder Executive Order 021 (18 Dec 2026):** Picayune G Mart and every legitimate customer's data are preserved. No business is removed to avoid sending it the pricing notice ([commercial-activation.md](commercial-activation.md)). The removal list names each business, and a business in doubt stays.

This document is the procedure. Following it removes nothing until the safety line below is met, and it does not decide what is removed.

## Safety line

Nothing is removed until all six conditions are recorded on issue #1048:

1. A production inventory per business, counts only (Step 1).
2. The current backup is verified.
3. A pre-cleanup backup is taken, with its identifier and time.
4. A restore is demonstrated in an isolated copy (issue #46, workflow `.github/workflows/restore-drill.yml`, described in [database-recovery.md](database-recovery.md)).
5. Records that must be kept are identified and retained.
6. The final removal list is confirmed by the founder in his own words.

## Step 1: inventory

Run `db/maintenance/clean_slate_inventory.sql` on the production database. It runs in a read-only transaction, selects counts only and ends with `ROLLBACK`.

How to connect: [database-recovery.md](database-recovery.md), step 2 of the restore rehearsal (the line that starts "Right away, record the totals on production") gives the way this project reaches production with `psql` and runs a read-only query. [migrations.md](migrations.md) also says to use `psql` for production changes. Neither document gives a ready command for running a script file, so the exact invocation is not established from the repository. Record the one you used on #1048.

The script prints two result sets:

- One row per business: id, name, created date, whether it is an unclaimed prospect, and counts of members, store staff, products, customers, quote requests, orders (and online pickup orders), invoices, invoice payments (count and total), plan orders (and activated ones), plan payments and refunds, subscription status, plan and payment method, whether a card subscription exists, journal entries (and posted ones), payroll runs (and paid ones), time entries, whether a storefront exists and is published, Aum executions and Aum objectives.
- One summary row: total businesses, and how many have an invoice payment, a plan payment, or either. These are the businesses that need the founder's "records that must be kept" decision.

Money received or refunded for a plan paid in person is in `plan_payments`, also for an order that is not activated yet. The order itself is in `plan_orders`, and a card plan has a Stripe subscription id. The script reports all three, and the summary counts a `plan_payments` row, an activated order or a Stripe subscription id as a plan payment.

Save both result sets on #1048 as the evidence for condition 1.

## Step 2: removal

The only removal path is the existing business-deletion code. Do not reset the database and do not run `DELETE` statements by hand.

What `repository.DeleteWorkspace` does (`internal/repository/workspace_data_repo.go`):

- It runs one business per transaction: `r.DB.Begin` at line 152, `tx.Commit` at line 204. If any step fails, nothing is removed.
- It locks the business row and reads the plan status (lines 158-164). If the plan is `active` or `past_due` it returns `ErrPlanActive` and removes nothing (lines 171-173). An in-person plan whose paid days and grace period are over counts as ended. A business with no subscription row counts as canceled.
- It sets `aumkeeper.delete_workspace` for this transaction only (line 177) so the otherwise immutable posted journals of this business can be deleted (`db/migrations/000042_allow_workspace_deletion.up.sql`).
- It deletes, in order (lines 182-195): invoices, orders, bank deposit matches, processor settlements, accounting lines, accounting journals, the unpinned sessions of the business's members, and then the business row. Everything else with a cascading foreign key to `workspaces` goes with the business row.
- It records the removal (lines 200-201): `INSERT INTO workspace_deletions (workspace_id, deleted_by)`. The table (`db/migrations/000042_allow_workspace_deletion.up.sql`) holds the business id, who deleted it and when, with none of the business's data.
- It keeps people's sign-ins (users); only their membership in this business goes (doc comment, lines 146-149).

What it deliberately keeps or does not cover, from the migrations:

- `entitlement_grants`: the row stays, with `workspace_id` set to null (`db/migrations/202612150700_entitlement_grants.up.sql:12`). `cmd/myapp/entitlement_test.go:253-267` checks that this is intended.
- `storefront_slug_claims`: the address name stays, with `workspace_id` set to null, so it can never serve another business (`db/migrations/000049_storefront_slug_claims.up.sql:1-5`).
- `prospect_audit`: no foreign key; "the trail outlives the workspace" (`db/migrations/202612160300_unclaimed_prospect_workspaces.up.sql:21-25`).
- `feedback`: `workspace_id` is set to null, the row stays (`db/migrations/000023_feedback.up.sql:4`).
- `workspace_deletions`: by design (see above).
- Outside the database: the code makes no call to Stripe, so nothing at Stripe changes. A business with a trial and a Stripe customer is deleted here and remains at Stripe.

Who may call it. The only route is `POST /data/delete` (`api/handlers/data.go:32,59`; registered at `cmd/myapp/main.go:1104-1105`). The handler (`api/handlers/data.go:126-156`) requires the signed-in account to have the owner role of that business (line 128), requires the owner to type the business name (lines 134-139), and acts only on the business of the signed-in session. A second route, for platform admins, is the Clean Slate page (#1116), described below. There is no command-line removal path.

### Platform-admin route: `/admin/clean-slate` (#1116)

Only `ADMIN_EMAILS` reach it; everyone else gets 404.

- `GET /admin/clean-slate`: the Step 1 inventory as a page, counts only. Totals of users, businesses, extra locations and storefronts, then one row per business with a *suggested* class: Protected, Legitimate (money records or notified), Demonstration (unclaimed prospect), Development (suggested by name) or Unverified. Only the founder classifies. It changes nothing.
- `GET /admin/clean-slate/preview?ws=<id>`: dry run for one business. It shows what would go, what stays and every blocker. Each look is recorded.
- `POST /admin/clean-slate/remove`: removes one business with the same steps as `DeleteWorkspace` (`deleteWorkspaceTx`), only when all of these hold:
  1. The business is in `CLEAN_SLATE_APPROVED_IDS`, the founder's confirmed list: comma-separated `id:code`, where `code` is the review code the dry run showed. **Unset by default: deploying this removes nothing.** If the value can't be read in full (an id without a code included), removal stays off.
  2. The business is not protected: any name containing "Picayune" (Founder Executive Order 021), or ids in `CLEAN_SLATE_PROTECTED_IDS`.
  3. No money records: no invoice payments, no plan orders, no card subscription, no active or past-due plan, no posted journals and no paid payroll. No custom domain that has not been removed: this route does not delete Fly certificates.
  4. It has not been sent the pricing notice. A notified business counts as legitimate, and no business is removed to avoid notifying it.
  5. The admin types the exact business name and `REMOVE`.

  The business row is locked and conditions 1 to 5, the review code among them, are checked again inside the removing transaction. `workspace_deletions.deleted_by` reads `platform-admin:<admin email>`.
- Review code: it covers every table whose rows would go with the business, read from the database's `ON DELETE CASCADE` foreign keys (and `accounting_lines`), so later tables are covered too. Only sign-in sessions are left out. Any row added, removed or changed after the review, such as a customer's quote request or an accepted owner claim, gives a new code and the old approval no longer applies; the founder reviews and approves again. A migration that rewrites rows does the same. The dry run lists the row count of each of those tables.
- Audit: `admin_removal_audit` (migration `202612182040`) records every preview, refusal (with every reason, including removal being off or `REMOVE` not typed) and removal. Each row holds the business id and name, the admin, the counts (quote requests and rows by table included) and the review code at that moment. It has no foreign key, so it outlives the business, and it is append-only (a trigger refuses UPDATE and DELETE).
- Tested by `cmd/myapp/clean_slate_admin_test.go`.

Setting `CLEAN_SLATE_APPROVED_IDS` in production is the founder's authorization step. It is set only after the six safety-line conditions are recorded on #1048, and is unset again when the removals are done.

Remove one business at a time, in the order the founder confirms, and run Step 3 after each.

## Step 3: checks

After each removal:

- Run `SELECT count(*) FROM workspaces WHERE id = <id>` and the per-table counts for that id: all zero.
- Run `SELECT workspace_id, deleted_by, deleted_at FROM workspace_deletions WHERE workspace_id = <id>`: one row.
- Run the inventory script again. Every other business shows the same counts as before.
- `/readyz` answers 200 (`docs/deploy-smoke.md`, "Readiness" in the endpoint list).

At the end:

- The inventory shows zero businesses, or exactly the businesses the founder chose to keep.
- `workspace_deletions` has one row for each removal.
- Users, the schema (`schema_migrations`) and the rows kept under "what it keeps" are still present.
- The deploy smoke check passes (`docs/deploy-smoke.md`). It runs on a deploy; if no deploy is due, run `deploycheck smoke` as that document describes.
- Record all of the above on #1048.

## Rehearsal evidence

Existing tests that call `DeleteWorkspace`. They need `TEST_DATABASE_URL` and run in CI.

| Test | What it proves |
|---|---|
| `cmd/myapp/data_test.go:184-221` (`TestExportAndDeleteBusiness`) | Admins cannot delete (184), a wrong name does nothing (189), an active plan is refused (194-199), then a delete with the right name removes customers, products, orders, invoices, invoice payments, staff, tasks, journals, lines, accounts, subscriptions and members, keeps the sign-in (213), records `workspace_deletions` (216) and leaves another business untouched (221) |
| `cmd/myapp/audit_test.go:220-226` | Active subscription refused; after cancel, deletion works and no audit records remain |
| `internal/repository/paid_through_dates_test.go:132-137` | Paid-up and in-grace in-person plans are refused; an ended one is deleted |
| `internal/repository/settlement_test.go:446` and `:567` | Settlements, deposit matches and bank deposits do not block deletion and are gone afterwards |
| `internal/accounting/payables_db_test.go:195` | A business with bill allocations deletes and none remain |
| `internal/repository/cash_drawer_test.go:179` | Drawer records are gone after deletion |
| `internal/repository/session_business_pin_test.go:121` | Sessions of the deleted business end; a person never in it stays signed in |
| `internal/repository/storefront_integration_test.go:116` | A business with a storefront deletes (the address name remains claimed) |
| `internal/aum/schedule_db_test.go:529` | Deleting while an Aum run is being submitted waits for the lock and is safe |
| `internal/aum/conversation/store_db_test.go:498` | Conversations and messages are gone; another business's conversation is intact |
| `cmd/myapp/entitlement_test.go:253-267` | The entitlement grant is kept, unlinked, with its owner hash |

Not rehearsed:

- A run against a restored copy of production. The restore drill has not been run against production snapshots ([database-recovery.md](database-recovery.md) says so).
- A run of the inventory script against production or a copy of it. CI runs it only on an empty migrated schema with one test business.
- Deleting many businesses one after another, or a business with real-world volumes of data (timing, locks).
- Removal of businesses that have a Stripe subscription (Stripe is not contacted).
- The platform-admin route against production data (it is tested in CI only).

## What this procedure does not decide

Which businesses are removed, which records must be kept (for example businesses with invoice or plan payments), whether to build an operator removal path, and what happens to the rows listed under "what it keeps". Those are founder decisions.
