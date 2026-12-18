# Clean Dawn handover

| | |
|---|---|
| **Purpose** | One place a new engineer or session starts: where AumKeeper stands, who decides what, which document is authoritative for each subject, what is owed, and how work moves to user-driven engineering and Google Docs-based strategic planning. It points at the authoritative documents instead of copying them. |
| **Asked for by** | Founder Executive Order 016, Operation Clean Dawn (#1048, deliverable `docs/clean-dawn-handover.md`), and Founder Executive Order 020, Operation Aum Memory (17 Dec 2026, 23:16 CT), priorities 8 and 9. |
| **Owner** | Founder. Maintained by documentation sessions under #1046; the EO 016 Session 0 (#1048) may extend it. |
| **Status** | Draft. Evidence as of 18 Dec 2026, about 05:30Z. |
| **Last verified** | 2026-12-18 |
| **Sources** | `main` at `59b8c84` (#1071), PR #1072 at `6d7e759`, issues #776, #1046, #1048, #1073, GitHub milestones, issues, pull requests and Actions history (REST API, read-only), and the documents linked below. No production host, Fly, Stripe or DNS account was reached. |

## 1. Where AumKeeper stands (18 Dec 2026)

- **Code and deploys.** Every commit on `main` up to `db0de92` is in production (deploy run 50221440385, smoke check passed). `59b8c84` (#1071, custom domain hardening, switch off) was deploying at about 05:17Z. Release Train 9 (#1072, #1070, #864, #996) waits for the custom-domain session's unlock on #776.
- **Selling.** Nothing can be ordered. Early access is a code constant (`internal/domain/early_access.go:6`): every business gets the Intelligent tier free and every new order and checkout is refused (`api/handlers/billing.go:103`). Specialist is also "Coming soon" (`internal/domain/subscription.go:237`). Ending early access needs a code change and a deploy.
- **Prices.** Free $0, Intelligent $69 a month, Specialist $690 a week per location. One plan table: [production-configuration.md](production-configuration.md#approved-saas-catalog). Earlier $500 records are kept there as price history.
- **Customers.** No capability is customer accepted. Every store in production is a development, demonstration or test store (EO 016). No payment is verified. See [capability-register.md](capability-register.md).
- **Company identity.** No document or page may name an incorporated company or a governing state until a registration is verified (Order 019). The legal drafts carry placeholders; the public footer is corrected by #1070.
- **Production evidence.** The deploy smoke check verifies readiness, the home page, the sign-in form and one features page. Signed-in checks are unverified on every deploy (no `SMOKE_SESSION`, #613). The restore drill (#46) has never run. Staging has never run. See [operational-state.md](operational-state.md).

## 2. Who decides what

| Area | Who | Source |
|---|---|---|
| Strategy, prices, legal entity, customers, money, production data removal | Founder | Founder executive orders; [AGENTS.md](../AGENTS.md) |
| Core engineering, merge queue, release trains, production deploys | Fable (engineering commander) | Orders 018 and 019, recorded on #776 |
| Custom domains (D08, epic #1061), until finished, blocked or handed back | Claude Pro session, with its own merge and deploy lock | Orders 018, 018-A, 018-B, confirmed by 019 |
| Institutional research, documentation, reconciliation, handover preparation | Claude Duet documentation workstream | Order 020 |
| Integration and deployment | One lock at a time, taken and released on #776 | Order 019 |

### Founder executive orders on record

Kept as history; a later order supersedes an earlier one only where they conflict. Dates are US Central.

| Order | Name | Date | Where | Still owed |
|---|---|---|---|---|
| 015 | Zero Backlog | before 17 Dec 2026, 15:51 | #776 | A disposition for every open issue; no register exists yet ([obligations-register.md](obligations-register.md)) |
| 015-A | Operation Institutional Memory | 17 Dec 2026, 15:51 | #1046 | Architecture and dependency maps, an archive of superseded orders, the 7 open audit findings |
| 016 | Operation Clean Dawn | 17 Dec 2026, 16:03 | #1048 | See section 4 |
| 018, 018-A, 018-B | Operation Aum Domain | 17 Dec 2026, 21:10 and 22:55 | #776, epic #1061 | #1058 sign-off, #1059 staging proof, #1060 founder token and test domain |
| 019 | Authority, company identity, Specialist per location | 17 Dec 2026, 22:48 | #776 (Fable, 05:07Z 18 Dec) | #1070 and #1072 merged in Train 9 |
| 020 | Operation Aum Memory | 17 Dec 2026, 23:16 | Founder chat; this document | This pull request and its remaining items |

The text of orders given only in chat is not in the repository. Section 6 proposes where they are archived.

## 3. Authoritative documents

[docs/README.md](README.md) is the index: one row per subject and the document that decides it. Start with:

- [AGENTS.md](../AGENTS.md): working rules, merge authority, pre-push checks, prices as decided.
- [capability-register.md](capability-register.md): what AumKeeper does, with one of seven statuses per capability, from evidence only.
- [operational-state.md](operational-state.md): infrastructure, security and money policy as evidenced, open discrepancies and founder decisions.
- [obligations-register.md](obligations-register.md): milestones, open issues and pull requests reconciled; founder actions; likely-done issues; duplicates.
- [development.md](development.md), [environment-variables.md](environment-variables.md), [roles.md](roles.md): build, configure and authorize.
- [deploy-smoke.md](deploy-smoke.md), [incident-playbook.md](incident-playbook.md), [database-recovery.md](database-recovery.md), [migrations.md](migrations.md), [staging.md](staging.md): operate and recover.
- [audits/1046-documentation-audit.md](audits/1046-documentation-audit.md): the 36 findings and how each was resolved.

## 4. Operation Clean Dawn status (#1048)

**Clean slate safety line (Article IV).** No production store may be removed until every item holds. As of 18 Dec 2026 none is evidenced:

| Condition | Status |
|---|---|
| Production inventory per business, counts only | Not done: `db/maintenance/clean_slate_inventory.sql` does not exist |
| Current backup verified | Daily snapshots last confirmed 10 Dec 2026 (#46) |
| Pre-cleanup backup taken, identifier and time recorded | Not done |
| Restore demonstrated in an isolated copy (#46, #1041) | Not done: the restore drill workflow has 0 runs |
| Records that must be kept identified and retained | Not done; SSN values must not be deleted until legal, payroll and retention requirements are verified (#156) |
| Final removal list confirmed in the founder's own words | Not done |

**Session 0 deliverables (#1048).**

| Deliverable | Status |
|---|---|
| `docs/clean-dawn-handover.md` | This document (draft) |
| `db/maintenance/clean_slate_inventory.sql` | Not started |
| Clean-slate removal procedure rehearsed on a local copy | Not started |
| Issue form for user-driven work (Article IX) | Not started; proposed in section 5 |
| `AGENTS.md`: session model and environment rules | Not started |
| Transition certification table | Section 8 |

## 5. Transition to user-driven engineering

Proposed for founder approval; nothing here changes merge authority.

1. **One intake.** Work starts only from a real user problem, a verified defect or an authorized obligation (EO 016 Article IX), filed through one issue form. The form asks: who hit it (role, never a name), what they tried, what happened, evidence, and whether money or data is at risk.
2. **Session model (EO 016).** Session 0 handover; Session 1 Product Command (triage and priorities); Session 2 onward, one identified issue each.
3. **Triage.** Each new issue gets one disposition within a day: do now, schedule (milestone), needs founder, duplicate of #N, or won't do. The same dispositions apply to the existing backlog ([obligations-register.md](obligations-register.md) lists 15 issues waiting only for a production check, 9 likely done and 14 duplicate groups).
4. **Documentation with each change.** A pull request that changes behaviour updates the authoritative document in the same pull request (#1046 rule) and moves the capability's row in [capability-register.md](capability-register.md).
5. **Truthful baseline.** Development stores are not customers; unpaid invoices are not revenue; "deployed" is not "verified".

## 6. Transition to Google Docs-based strategic planning

#1046 sets the split: the repository is the technical record; Google Drive is the executive and institutional knowledge headquarters. Proposed for founder approval:

| Kept in Google Docs (private) | Kept in the repository (public) |
|---|---|
| Strategy and plans: the 100-paying-businesses goal, sequencing, budgets | What the code does, how to build, deploy, operate and recover it |
| Founder executive orders, full text, including chat-only orders | The order number and date, and the rule it set, where engineering needs it |
| Commercial policy drafts, pricing reasoning, prospect lists | The decided prices and plan rules (one plan table) |
| Legal entity, counsel notes, contracts | Placeholders until a decision is verified and public |
| Founder decision log | Issue numbers that record each decision |

Rules: nothing private moves into the repository (it is public); repository documents cite decisions by issue number, never by Drive link; each strategic Google Doc carries the same header as repository documents (purpose, owner, status, last verified, sources). On 18 Dec 2026 the connected Drive held no AumKeeper headquarters folder, so the documents above are not yet created.

## 7. Duplicated, obsolete and contradictory documentation

- **Resolved by #1072**: the plan table, merge-authority statements, rollback commands, staging drill, email setup and the repository docs list now have one home each, linked from the others.
- **Historical, keep as is**: [project-workspaces-audit.md](project-workspaces-audit.md), [register-audit.md](register-audit.md), [us-regional-retail-verification.md](us-regional-retail-verification.md) and `audits/537` to `audits/567` are pinned to old commits. They are evidence, not current state.
- **Still contradictory, outside documents**: `.env.example` (Standard, $500) until #1070 merges; the unused launch-offer card in `api/templates/billing.html` (dead code); six open issue bodies with the $500 price; open issues contradicted by founder decisions (#322 Shopify pilot, #156 SSN key rotation, #615 freeze). Details in [obligations-register.md](obligations-register.md) and [operational-state.md](operational-state.md).
- **Overlapping, should be merged**: the release gates in [commercial-release-gate.md](commercial-release-gate.md) and five release-gate issues (#47, #117, #145, #151, #871).

## 8. Transition certification

| Item | Evidence | Status |
|---|---|---|
| Documentation audit findings resolved | [audits/1046-documentation-audit.md](audits/1046-documentation-audit.md) | 29 of 36 resolved by #1072; follow-up in this pull request; 7 wait on founder actions |
| One authoritative document per subject | [README.md](README.md) | Done for every subject listed; support procedure missing |
| Capability register with seven statuses | [capability-register.md](capability-register.md) | Draft, 62 rows, 0 customer accepted |
| Obligations reconciled | [obligations-register.md](obligations-register.md) | Draft; no issue was closed or changed |
| Prices consistent at $690 Specialist | Plan table; `subscription.go` | Docs and code consistent; `.env.example` after #1070 |
| No unsupported incorporation statement | Legal drafts; footer | Docs done in #1072; footer after #1070 |
| Restore demonstrated | #46 | Not evidenced |
| Signed-in production checks | #613 | Not evidenced |
| Clean slate | #1048 Article IV | Not started; safety line not met |
| Architecture and dependency maps | none | Not done |
| Archive of superseded orders | Section 2 (index only) | Partial; full texts belong in Google Docs |
