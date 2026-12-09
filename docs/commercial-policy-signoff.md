# AumKeeper 100 — commercial policy signoff

Refs #146, #41, #55, #62, #42. Internal review checklist, not published terms or legal advice.

## Owner and counsel approval required

- Confirm legal entity, jurisdiction, mailing address and monitored support mailbox.
- Confirm $69 monthly Standard subscription, trial conversion, renewal disclosure, cancellation timing and refund rules. Do not promise refunds or response times until approved.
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


## Staff identifier removal

1. Deploy the application that omits SSNs and verify all running instances use it. Confirm that the add and edit workflows and workspace exports work without the legacy fields.
2. Review retention for primary storage, backups, replicas, and any recovery snapshots. Obtain explicit owner approval for the production purge in #156 before running a separate migration.
3. Validate the removal on disposable PostgreSQL using sample staff, wage, and attendance records. In production, record aggregate counts and schema checks only. Confirm that staff, wages, and attendance remain intact and that both legacy columns are gone.
4. Keep the encryption key under its existing controls until any retained copy that contains encrypted identifiers has expired or been removed under the approved policy. A rollback after the purge must use a release that operates without either legacy column.
