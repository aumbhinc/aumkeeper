# AumKeeper 100 — commercial policy signoff

Refs #146, #41, #55, #62, #42. Internal review checklist, not published terms or legal advice.

The [privacy and terms draft](legal-review-draft.md) uses the placeholders `[legal entity name]` and `[governing state]`. The legal entity name, its state of registration and the governing law are a founder decision and are not yet verified; nothing may be published until they are. The Help page lists `support@aumkeeper.com`. Confirm the mailing address and verify receipt at the support mailbox during signoff.

## Owner and counsel approval required

- Confirm legal entity, jurisdiction, mailing address and monitored support mailbox.
- Confirm the Intelligent subscription ($69 monthly; see the [plan table](production-configuration.md#approved-saas-catalog)), trial conversion, renewal disclosure, cancellation timing and refund rules. Do not promise refunds or response times until approved.
- Inventory staff contact, compensation and time records. Document their purpose, retention, deletion, subprocessors, and security controls. The owner approved removal of staff SSN collection in #42. The privacy notice should describe both the updated onboarding form and the handling of any previously collected identifiers.
- Verify workspace export and owner-authorized deletion, including backup retention and legal holds.
- Review terms and privacy notices with counsel before publishing; link approved versions from signup, footer and account menu.

## Support readiness

- Test signed-in feedback delivery and admin inbox; verify a monitored mailbox for prospective customers and users unable to sign in.
- Publish help for sign-in, trials, billing, cancellation, products, orders, invoices, staff, exports and deletion.
- Agree support hours, response targets, incident escalation and responsible owner.
- Never request passwords, login links, payment card numbers or SSNs in support messages.

## Evidence required before closure

Record approved policy versions, reviewer and date; successful support delivery and escalation test; two-tenant export/deletion tests; public link checks; owner signoff. No legal or operational commitments are approved by this document.

## Staff identifier removal (#156)

Before execution, verify that every running application instance uses a release that omits staff SSNs. Review retention and legal holds for backups, snapshots, replicas, and archived WAL. Do not run the purge until legal, payroll and retention requirements are verified (founder decision recorded on #156, 16 Dec 2026 05:03Z, the evening of 15 Dec in US time); until then only stop collection and exposure. Obtain explicit owner approval for the target instance, database, and maintenance window. Test staff add, edit, and export using the compatible release.

The [manual PostgreSQL script](../db/maintenance/purge_staff_ssns.sql) is outside the application migrations. The operator supplies the approved database name as the `expected_database` psql variable. Verify the connected instance independently before running it. The script checks the database name and migration history and removes both legacy columns in one transaction. It then rewrites the live staff table with `VACUUM FULL`, which holds an exclusive lock and requires space for another copy of the table and its indexes.

After approval, use a PostgreSQL service profile for the independently verified instance. Supply the approved database name from the change record.

```sh
PGSERVICE=approved-aumkeeper-instance psql -X \
  --set=expected_database=approved_database_name \
  --file=db/maintenance/purge_staff_ssns.sql
```

Record only aggregate evidence. Verify that both columns are absent, the rewrite completed, existing payroll and time records are intact, and staff add, edit, and export still work. If the rewrite fails after the column drop commits, the columns remain absent. Retry the script during the maintenance window to finish the rewrite.

Treat retained backups, recovery snapshots, and archived WAL as potentially containing legacy identifiers. Keep the key under its existing controls until those copies have expired or been removed under the approved retention policy. Any recovery from an older snapshot must use an application release compatible with both schemas and repeat the approved purge before the restored database returns to service.

## Audit history retention (#61)

Owners can view their workspace's history under Your Data. Audit events include the actor, record ID, changed fields, and timestamp. The history is append-only and has no age-based deletion, so events remain available for at least one year while the workspace exists. The existing authorized workspace deletion removes that workspace's audit history with its other data.
