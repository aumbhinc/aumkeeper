# Clean Dawn handover

Founder Executive Order 016 (issue #1048). One page for any agent picking up engineering: where things are, how work reaches production, what is held and what is still owed. It points to the authoritative record instead of copying it. Written 18 Dec 2026.

## Where the truth lives

| What | Where |
|---|---|
| The code and the technical record | This repository. [README.md](README.md) is the index of documents and says which one is authoritative for each subject |
| What is in production now, who holds the release lock, every merge and deploy | Issue #776, the ledger. It changes with every release, so nothing here repeats it |
| How sessions work: claims, branches, checks, who merges | [AGENTS.md](../AGENTS.md) |
| Actions only the founder can take | Issue #1073, the one founder checklist |
| What the documentation still gets wrong or lacks | [audits/1046-documentation-audit.md](audits/1046-documentation-audit.md) |
| What each capability has reached: planned, implemented, deployed, verified, customer accepted | [capability-register.md](capability-register.md) |
| What is verified in production for infrastructure, security and money policy; open founder decisions | [operational-state.md](operational-state.md) |
| Milestones, open issues and pull requests reconciled: waiting for a production check, likely done, duplicates | [obligations-register.md](obligations-register.md) |
| Variables, roles, local setup | [environment-variables.md](environment-variables.md), [roles.md](roles.md), [development.md](development.md) |

## How work reaches production

1. A session claims an issue, works on `claude/<issue>-<slug>` and opens a pull request. CI is the build and test environment when a session has no toolchain.
2. An authorized agent other than the author reviews each pull request at its exact head. The agent holding the LOCK may put several qualified pull requests on a release train: each is merged at its exact head onto a train branch, with nothing edited by hand there. One CI run covers the combination.
3. One merge to `main` deploys to production. The deploy runs the smoke check and rolls back by itself if it fails ([deploy-smoke.md](deploy-smoke.md)).
4. Only one session integrates and deploys at a time: `LOCK` and `UNLOCK` on #776.
5. A migration that changes an existing money table waits until a database restore has been rehearsed ([database-recovery.md](database-recovery.md), issue #46).

An issue has four separate states: merged, deployed, verified (by test, or on production) and accepted by a customer. An issue that a merge closed gets a status table saying which of these hold, or is reopened with the exact check still owed (Founder Executive Order 016-B).

## Who decides what

Founder Executive Order 029 (Operation Aum Autonomy, #1122) replaced the commander model on 18 Dec 2026. The rules are in [AGENTS.md](../AGENTS.md); the record of what was superseded is [governance.md](governance.md).

- The founder is the only executive authority. Fable, Opus, Claude Pro, Duet and any other agent the founder authorizes are independent peers with equal engineering authority, reporting to the founder directly. No agent supervises another.
- Any authorized agent may merge and deploy a qualified pull request under the one LOCK on #776.
- The Claude Pro session keeps the custom domain work (D08, epic #1061) until it is finished, blocked or handed back (Orders 018 and 019).
- The founder keeps: commercial activation and prices, deleting production customer data, outside communication, new spending, business strategy, exceptions to security and financial safeguards, ownership and banking, legal and regulatory commitments, turning on automated charges.

## What is held, and why

- Pull requests that change existing money tables: held for the restore rehearsal (#46). The workflow for it is on `main`; running it is a founder step.
- Anything that needs a price, legal, DNS or account decision: listed on #1073.
- Removal of the existing stores: [clean-slate.md](clean-slate.md). Nothing is removed until its six conditions are recorded on #1048. The code has no operator removal path: a business can be deleted only by its own owner, signed in. How the existing stores are removed is therefore a founder decision that is still open.

## What production still owes

Sessions cannot sign in to production. They see deploy logs, the smoke check and public pages. Every issue that is deployed but not checked signed in says so in its last status comment and names the check. Search the open issues for "not verified on production". A `SMOKE_SESSION` secret or a person closes them (#1073).

## Sessions and intake from here on (Order 016)

- Session 0 is this handover. From then on each session works one identified issue. (Order 016 also named Session 1 "Product Command"; Order 029 retired that role: product priorities come from the founder.)
- New work starts from a real user's problem, a problem observed at a business, or a verified defect, filed through the feedback form in `.github/ISSUE_TEMPLATE/customer-feedback.yml`. Security, reliability and infrastructure work is always in scope.
- No further speculative feature work (Order 016-B).

## Environments and the commercial baseline

- Development, staging ([staging.md](staging.md)) and production stay apart. No demonstration or test store is created in production.
- The stores in production are development, demonstration or test stores (Orders 016 and 019), except Picayune G Mart and any other legitimate business, whose data is preserved (Order 021). No store counts as a paying customer until a plan payment is recorded, and an unpaid invoice is not revenue.
- Prices: the plan table in [production-configuration.md](production-configuration.md). Automated card billing is off until the founder turns it on.

## What could not be reached

- Other chat sessions and anything they did not push. Their work was recovered from pushed branches and from #776 only. No session posted a handover on #1046 or #1048.
- The first documentation session (#1046) left no branch and no checkpoint; the audit was restarted on 18 Dec 2026.
- Planning documents outside the repository: the Google Drive connected to the then commander's session held no engineering planning document on 18 Dec 2026. If planning lives in another account, link it from this page.
- Production data: no session has read it. The inventory in [clean-slate.md](clean-slate.md) has not been run.

## Executive orders on record

Added by Operation Aum Memory, which Duet initiated (register number 020). The founder issued every order here except 020: see the "Originated by" column. Kept as history: a later order supersedes an earlier one only where they conflict. Dates are US Central. The full text of orders given only in chat is not in the repository.

| Order | Name | Originated by | Date | Where | Still owed |
|---|---|---|---|---|---|
| 015 | Zero Backlog | Founder | before 17 Dec 2026, 15:51 | #776 | A disposition for every open issue; no register yet ([obligations-register.md](obligations-register.md)) |
| 015-A | Operation Institutional Memory | Founder | 17 Dec 2026, 15:51 | #1046 | Architecture and dependency maps, an archive of superseded orders, the 7 open audit findings |
| 016, 016-B | Operation Clean Dawn | Founder | 17 Dec 2026, 16:03 | #1048 | See "Transition certification" |
| 018, 018-A, 018-B | Operation Aum Domain | Founder (confirmed in Order 019) | 17 Dec 2026, 21:10 and 22:55 | #776, epic #1061 | #1058 sign-off, #1059 staging proof, #1060 founder token and test domain |
| 019 | Authority, company identity, Specialist per location | Founder | 17 Dec 2026, 22:48 | #776 | Done in release train 9 (#1070, #1072) |
| 020 | Operation Aum Memory | Duet (an agent), not the founder. On 18 Dec 2026, 00:47, the founder kept its shipped work and said no rollback is needed for the attribution | 17 Dec 2026, 23:16 | #1076 | Registers above; the items in [operational-state.md](operational-state.md) |
| 021 | Operation Aum Revenue: conditional authorization to end early access | Founder | 18 Dec 2026, 07:21 | #776; [commercial-activation.md](commercial-activation.md) | The ten conditions for #1082: pricing notice, notification period, preview, mail verification, the verified Intelligent journey |
| 022 | Operation Aum Storefront: five ways to create a store, one entry point, and delivery of a prepared store from a platform admin to its owner | Founder, through ChatGPT | 18 Dec 2026, 13:57 | #1098, #776; [audits/1098-storefront-creation-audit.md](audits/1098-storefront-creation-audit.md) | Phase 1: #889, then production verification of #870 and #871. Phase 2: milestone D09 (#1101 to #1106) and #930. The platform administrator address changes by the founder-only steps on #889 |
| 023 | Operation Aum Commerce: commercial readiness and first customer success | Founder, through ChatGPT | 18 Dec 2026, 13:59 | #1099, #776 | Each of the eight acceptance scopes verified on production; a first paying business shown from payment records (#944) |
| 024 | Operation Aum One: complete business operating-day acceptance | Founder, through ChatGPT | 18 Dec 2026, 14:02 | #1100 | Gaps mapped to existing issues; the authorized Picayune G Mart operating-day rehearsal (#942) |
| 025 | Operation Aum Economy: AI usage conservation within the three-session limit | Founder, through ChatGPT | 18 Dec 2026, 14:10 | #1111 | Usage reported with evidence on #776; no additional credits bought without founder approval |
| 026 | Command Consolidation: one Fable command session; other Fable sessions hand over; no usage figures in public records | Founder | 18 Dec 2026, 14:30 | #776 (20:33Z) | Command items superseded by 029. Still in force: no new sessions or duplicate work; no account usage figures in public records; deleting old revisions of #1111 and the 15 Dec #776 entry (founder) |
| 027 | Merge Authority Amendment: Fable, Claude Pro, Opus and Duet may merge qualified pull requests under one LOCK | Founder | 18 Dec 2026, 14:33 | #776 (20:33Z), #1119 | Extended by 029 to every authorized agent; its gates stand |
| 028 | Commander Conservation Mode: Fable keeps architecture and blockers, delegates routine work | Founder | 18 Dec 2026, 14:35 | #776 (20:36Z) | Command role superseded by 029. Still in force: no polling, duplicate audits or long reports; maximize verified delivery per unit of usage |
| 029 | Operation Aum Autonomy: independent engineering units, no commander, founder-reserved decisions | Founder | 18 Dec 2026, 14:38 | #1122, #776 (20:38Z); [governance.md](governance.md) | Governance PR with independent review (this change) |

Numbers 022 to 029 follow the time of issue; 026 to 029 were numbered here, by Order 029's instruction to reconcile its number with this register. The founder issued 022 to 025 through ChatGPT, which filed them as issues, and confirmed their origin in chat on 18 Dec 2026, 14:26. Since 020, an order is recorded as the founder's only when he gave it to a session directly or confirmed it. 026 to 029 came from the founder directly (#776; #1122).

## Strategic planning in Google Docs (proposal for the founder)

#1046 sets the split: the repository is the technical record and Google Drive is the executive headquarters. Proposed:

| Google Docs (private) | Repository (public) |
|---|---|
| Strategy, sequencing and budgets toward 100 paying businesses | What the code does; how to build, deploy, operate and recover it |
| Full text of founder executive orders, including chat-only ones | Order number, date and the rule engineering needs |
| Pricing reasoning, commercial drafts, prospect lists | Decided prices: one plan table |
| Legal entity, counsel notes, contracts | Placeholders until a decision is verified and public |
| Founder decision log | The issue number that records each decision |

Rules: nothing private moves into the repository; repository documents cite decisions by issue number, never by a Drive link; each planning document carries the same header as repository documents (purpose, owner, status, last verified, sources). No such Google Docs exist yet.

## Transition certification

| Item (Order 016) | Evidence | State |
|---|---|---|
| Index of authoritative documents | `docs/README.md` | done |
| Documentation findings resolved | `docs/audits/1046-documentation-audit.md`: 29 of 36; the other 7 wait on the founder (#1073) | partly |
| Capability register with seven statuses | [capability-register.md](capability-register.md): 62 capabilities, 0 customer accepted | draft (Operation Aum Memory) |
| Read-only production inventory | `db/maintenance/clean_slate_inventory.sql`, checked by `db/clean_slate_inventory_test.go` | written; not run on production |
| Removal procedure | [clean-slate.md](clean-slate.md) | written; rehearsed only by the existing deletion tests, not on a restored copy |
| Restore demonstrated in an isolated copy | none yet | not evidenced (#46) |
| Founder-only actions in one list | Issue #1073 | done |
| Intake form for user-driven work | `.github/ISSUE_TEMPLATE/customer-feedback.yml` | done |
| Session model and environment rules in `AGENTS.md` | `AGENTS.md`, "Sessions and usage" | done |
| Handover from every engineering session | none received | not evidenced |
| Final removal list confirmed by the founder | none | not evidenced (#1048) |
