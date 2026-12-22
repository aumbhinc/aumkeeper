# Aum Influencer: terminology, scope and change log

Founder directive: Operation Aum Influencer, issue #1196 (approved 20 Dec 2026). Scope confirmed by the founder in chat on 20 Dec 2026: **only the professional role is renamed**. This page is authoritative for the terminology and for what the rename does and does not change.

> **Aum Influencer — Influence through value creation.**
> Influence is not how many people follow you. It is how many people benefit from what you do.

## Glossary

| Term | Meaning | In code and records |
|---|---|---|
| **Aum Influencer** | A professional outside a business who creates value for it: an accountant, developer, consultant, engineer, creator, mentor, connector, legal professional and so on. Today the product supports one way to do this: running named Aum tools under the owner's time-limited grant. | `aum.RoleSpecialist` (stored value `specialist`), `aum_access_grants.specialist_id`, `Grant.SpecialistID` (JSON `specialist_id`), `assistant.SpecialistScope`, `Tool.Specialists`. Display name: `domain.InfluencerName`. |
| **Professional classification** | What kind of professional the Influencer is (accountant, developer and so on). Kept alongside the Influencer identity; credentials and licensing are not replaced by it. | Not modelled in code yet (see roadmap). |
| **Aum Impact Score** | A planned measure of an Influencer's verified value: verified contributions, customer satisfaction and economic value. Never followers or popularity. | Not built. Proposed, not live (see roadmap). |
| **Lifeline partner** | An agent that helps another on overlapping work (Operation Aum Lifeline). Engineering term, unrelated to Influencers. | GitHub issues only. |
| **Specialist (plan)** | **Unchanged.** The paid plan: Intelligent plus a dedicated on-site product specialist, $690/week per location. | `domain.PlanSpecialist` / `TierSpecialist` (`specialist`), Stripe `STRIPE_SPECIALIST_PRICE_ID`, `subscriptions.plan = 'specialist'`. |
| **Product specialist (on site)** | **Unchanged.** The person the Specialist plan provides at the location. A service the plan sells, described in the plan's terms. | `FeatureOnSite`. |

## What the rename does not change

These need separate founder approval (#1196):

- The Specialist plan: its name, the $690/week per-location price, its features, its Coming soon state and its ordering gate (#979).
- Billing identifiers, the `plan` check constraint, Stripe price IDs, entitlements, contracts, invoices, receipts and historical records.
- Legal terms and copy already sent to customers, including advance pricing notices already issued (#1086, #1094). The notice text in `internal/lifecycle/pricing_notice.go` is not changed here; it changes only with #1094 and only for notices not yet issued.
- Stored and internal identifiers for the role: database columns and values, JSON fields, Go names and routes. Renaming them would need a reviewed migration and gains nothing a customer can see. Two tests lock this: `TestInfluencerRenameLeavesSpecialistPlanUnchanged` (`internal/domain`) and `TestInfluencerKeepsStoredGrantIdentifiers` (`internal/aum`).
- Authorization: grants, consent, the 30-day limit, tool opt-in (`Specialists: true`), tenant isolation and independent review are unchanged.
- Historical founder orders and audit records. They keep the word they used; this page is the dated supersession note.

## Supersession note (20 Dec 2026)

From 20 Dec 2026, where an earlier document, order or audit says "specialist" for a person outside the business working under an owner's grant or giving remote help (for example #643, #650, #870, #1178 "secure specialist assistance"), read **Aum Influencer**. Where it means the paid plan or the on-site product specialist that plan provides, it still means the **Specialist** plan.

## Inventory (`main` at 3e74394, 20 Dec 2026)

`grep -rIi specialist`, excluding `.git`: 94 files, about 490 occurrences. No occurrence of "influencer" before this change.

| Area | Files | Occurrences | Meaning |
|---|---|---|---|
| `internal/` | 44 | 261 | Mostly the plan (tiers, catalog, billing, entitlements); the role in `internal/aum` (grants, executor, registry, tools) and `internal/assistant/specialist_scope.go` |
| `docs/` | 18 | 105 | Both; role mainly in `roles.md`, `capability-register.md`, `audits/547-session-tenant-trace.md` |
| `cmd/` | 7 | 65 | Plan (tests and admin tooling) |
| `api/` | 14 | 27 | Plan (billing, entitlement messages, domain settings, public assistant) |
| `db/` | 8 | 22 | Plan check constraint and prices; `aum_access_grants.specialist_id` |
| `AGENTS.md` | 1 | 4 | Plan |
| `.env.example`, `.github/ISSUE_TEMPLATE/customer-feedback.yml` | 2 | 5 lines | Plan (Stripe price note; "specialist visit" as a feedback source) |

By meaning: about 132 occurrences name the plan, about 46 the role; the rest are tests and comments of either kind. One is unrelated ("beer and wine specialists", `api/templates/audiences.html`) and stays.

The role has no customer-facing screen on `main` today (grants are created through the API; see `capability-register.md`). Customer-facing text that says "specialist" is plan copy, plus `RemoteSupportLine`.

## Change log

| Date | Change | Where |
|---|---|---|
| 2026-12-20 | Glossary, scope, supersession note and inventory | this page; index row in `README.md` |
| 2026-12-20 | Display terminology constants | `internal/domain/influencer.go` |
| 2026-12-20 | Compatibility tests for the plan and stored identifiers | `internal/domain/influencer_test.go`, `internal/aum/influencer_test.go` |
| 2026-12-20 | Role renamed in the roles and capability documents; plan wording kept | `roles.md`, `capability-register.md` |
| 2026-12-20 | Grant doc comment names the Aum Influencer | `internal/aum/grants.go` |
| 2026-12-20 | Grant refusal message says "cannot be granted to an Aum Influencer"; remote support wording in `commercial-activation.md`; comments reflowed so no cited line numbers move | `internal/aum/grants.go:69`, `entitlement.go:33`, docs |
| 2026-12-20 | Approved remote support wording on the Billing page plan list | `internal/domain/subscription.go` (`RemoteSupportLine`), comments in `entitlement.go`, `plan_copy.go` |

Not changed here, to avoid conflicts (Lifeline): `internal/aum/registry.go` (open PR #844), `AGENTS.md` (open PR #1194), the pricing notice (#1094), plan copy in #1095, #979 (also edits `subscription.go`, near line 233; the `RemoteSupportLine` comment and constant here do not overlap it), and Connect (#1183). Each owner applies this glossary when their PR next changes that text.

## Outside the repository

| Surface | State on 20 Dec 2026 |
|---|---|
| Google Drive (Founder Office) | Five native documents updated and read back by the founder's office (comment on #1196, 16:55Z). The rest of the Drive corpus is not reconciled yet. |
| Slack | Not connected to the engineering session; not inventoried. |
| Production site and emails | No customer-facing role text to change (see Inventory). Plan copy unchanged by design. |
| Stakeholder communications | Founder-only (external communication). Drafts go to the founder; nothing is sent by agents. |

## Founder decisions

1. **Remote support wording** (approved 20 Dec 2026): future customer-facing materials say "Remote professional support from Aum Influencers". The plan line keeps the #730 qualifiers: `domain.RemoteSupportLine` = "Remote professional support from Aum Influencers, by request, with the owner's consent and subject to availability" (test `TestRemoteSupportLineNamesAumInfluencers`). Previously issued pricing notices, agreements and records keep their original words.
2. **Platform milestones** (approved 20 Dec 2026): the Aum Influencer platform is built in nine milestones, each its own issue: registration and verification, profiles and portfolios, discovery and matching, scoped assignments, owner-confirmed satisfaction, Aum Impact Score, reputation, earnings (needs separate financial approval), Aum AI recommendations. Influence is earned through contribution, never followers, popularity or paid rankings.
3. **Stakeholder announcement:** not sent until the terminology and rollout are verified.
