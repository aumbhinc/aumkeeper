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
