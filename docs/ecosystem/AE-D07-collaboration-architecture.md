# AE-D07 Stakeholder Collaboration Architecture

| Field | Value |
|---|---|
| Document ID | AE-D07 |
| Title | Stakeholder Collaboration Architecture |
| Version | 0.1 draft |
| Revision date | 2026-12-21 |
| Responsible agent | Worker W2 (Operation Aum Ecosystem) |
| Approval status | Draft, awaiting founder approval |
| Related GitHub issues | #1253 (Operation Aum Ecosystem), #1255 (Operation Quiet Prosperity), #1182 and #1175 to #1181 (Operation Aum Connect), #1250 (AumMarket), #1251 (AumChef), #1252 (AumFood), #1254 (AumGrowth), #1196 and #1209 to #1217 (Aum Influencer), #1197 (stakeholder connectivity), #468 (multiple businesses per login), #870 and #914 (support access), #643 (specialist grants), #140 (tenant isolation) |
| Canonical home | `docs/ecosystem/AE-D07-collaboration-architecture.md` in aumbhinc/aumkeeper |
| Open decisions and dependencies | Architecture review of the business-to-business trust boundary (section 3); #468 multiple businesses per login; #1178 delivery of the consent-scoped access model; PR #1222 review outcome; AumMarket public listing versus the 20 Dec "no public listing of stores" decision; one attribution system for #1180 prospect links and AE-D20 referrals; referral compensation (founder-reserved, #1255); counsel review of collaboration terms. Full list in section 12. |

**Status legend.** Every component carries exactly one state. *Implemented*: code on `main` at `c0bd741`, cited. *Approved*: a founder decision is cited; code may not exist. *Proposed*: design only. *Blocked*: cannot proceed until the named dependency clears. Implemented means on `main`; it does not mean production verified (see `docs/capability-register.md` for deploy and verification status).

## 1. Purpose and scope

The founder order for Operation Aum Ecosystem (#1253) asks for one identity with many authorized capacities, and for collaboration between business owners, consumers, employees, chefs, farmers, suppliers, creators, professionals and others, under the rule that no stakeholder sees another's private business data without authorization. Operation Quiet Prosperity (#1255) adds that the initiatives are one architecture: AumKeeper, AumMarket, AumChef, AumFood, AumGrowth, Aum Influencers and Aum, with no new apps, duplicate databases or overlapping permission systems.

This document specifies stakeholder collaboration as an extension of the access model AumKeeper already has. It is the shared mechanism AumMarket, AumChef, AumFood, AumGrowth and Aum Influencers use for consent, scope, revocation and audit.

Out of scope: payments and payouts between stakeholders (Blocked on separate financial approval, #1216 and AC06 in #1251), referral compensation (founder-reserved, #1255), certification rules (AumTrust, in the certification and compliance framework deliverable), and food classification (AumFood taxonomy deliverable).

## 2. Home: a capability of Operation Aum Connect

**Founder decision (relayed by Big Cat I, 20 Dec 2026): there is no separate "AumConnect" programme.** The original ecosystem order proposed "AumConnect" as stakeholder collaboration infrastructure; that name collided with the existing Operation Aum Connect (#1182, parent #1175, milestones #1176 to #1181). Stakeholder collaboration is therefore presented as a capability of Operation Aum Connect, not a parallel programme. No code, route, table or customer text should introduce a second "AumConnect".

What Operation Aum Connect contains today, and what collaboration reuses:

| Milestone | Scope (from the issue) | State | Reuse by stakeholder collaboration |
|---|---|---|---|
| #1176 M1 Remote service foundation | Responsive `/connect` entry, demo entry, clear labelling of unavailable features | Proposed (no `/connect` route on `main`) | Entry point can later list a business's active collaborations |
| #1177 M2 Guided walkthroughs | Role-aware tours with resume, skip, replay | Proposed | Tours for accepting and revoking a collaboration |
| #1178 M3 Remote specialist assistance | Explicit consent, tenant-scoped expiring access, visible session, revoke, audit, negative and cross-tenant tests | Proposed as a milestone; built on Implemented `aum_access_grants` and `support_delegations` | **The access model collaboration agreements reuse** (section 6) |
| #1179 M4 Live demonstrations and training | Existing meeting tools, booking, isolated demo, training center | Proposed | Not used |
| #1180 M5 Remote customer activation | Personalized prospect links, transparent conversion analytics, remote first sale | Proposed | **Must share one attribution system with referrals** (conflict 3) |
| #1181 M6 Commercial expansion | Days 4 to 30 funnel targets | Proposed | Not used; collaboration is not part of its targets (conflict 2) |

The #1178 model is: the owner consents explicitly; access is scoped to one tenant and named capabilities; it expires on its own; the owner sees it while active and can revoke it at once; every grant, use and revocation is logged; tests prove refusal outside scope and across tenants. Collaboration agreements use the same model, with the same tables where possible.

## 3. Architectural conflicts

These need an architecture review before any collaboration code is written. They are reported, not resolved.

**Conflict 1: a new trust boundary.** Everything in #1182 is staff-to-prospect or professional-to-customer: AumKeeper staff or an Aum Influencer is invited into one business by its owner, and access flows one way. Stakeholder collaboration is business-to-business across workspaces: a chef's workspace and a store's workspace each own objects and each grant the other something. The existing access tables have one `workspace_id` and one outside user (`aum_access_grants.specialist_id`, `support_delegations.workspace_id`); neither can represent two owning parties or mutual grants. Extending them is a new trust boundary, not a configuration of #1178. It needs its own threat model, negative tests (section 7.2) and independent architecture review. Until then it is Proposed.

**Conflict 2: deadlines.** #1182 carries proposed targets of 3, 12, 24, 48 and 72 hours (#1176 to #1180) and a 30-day commercial expansion (#1181) aimed at remote customer acquisition. Placing collaboration under Operation Aum Connect must not pull Proposed collaboration features into those deadlines or into the P0 priority of the remote acquisition work, and must not divert work from customer activation (#1198). Collaboration phases (section 10) carry their own schedule after #1178 ships.

**Conflict 3: one attribution system.** #1180 specifies personalized prospect links with transparent conversion analytics. AE-D20 (organic marketing and referrals) specifies referral attribution: origin, introductions, activation, genuine orders, anti-fraud. AumGrowth (#1254 AG05) adds campaign attribution. These measure the same thing (who brought this business or this order) and must be one system: one link and token format, one attribution record, one consent and privacy rule, one anti-fraud check. Building them separately would create duplicate tables and conflicting counts, which #1255 forbids. Owner of the unified design: to be named by the founder or Big Cat I (decision D3).

## 4. What exists today

| Component | State | Evidence | Relevance |
|---|---|---|---|
| One user record per person, signed in by emailed link, optional two-factor | Implemented | `domain.User`, `internal/domain/account.go`; `api/handlers/onboarding.go`; `internal/totp` | The single identity every capacity hangs off |
| Workspace (one business) with roles owner, admin, member in `workspace_members` | Implemented | `account.go:35-37`; `db/migrations/000004_create_accounts.up.sql:47` | First kind of capacity: a role inside a business |
| A user may own or belong to only one workspace | Implemented (limit) | `ErrWorkspaceExists`, `internal/repository/account_repo.go:16` | Blocks "a chef who also owns a shop" today |
| Multiple businesses per login | Proposed | #468, open; Planned in `docs/capability-register.md` | Prerequisite for people with several capacities |
| Team invitations with expiry, role limits by inviter | Implemented | `db/migrations/000006_create_invitations.up.sql`; `InviteRolesFor`, `internal/services/team_service.go:38-47`; `/invite`, `cmd/myapp/main.go:1152` | Pattern for invite and accept |
| Store PIN sessions (staff on a shared device, no user ID) | Implemented | `Account.StoreStaffID`; `api/handlers/store_session.go:28-38` | Employee capacity without an account |
| Owner-granted Aum access for an outside professional: named tools, consent text, at most 30 days, revocable, event log | Implemented | `internal/aum/grants.go:19,46,108`; `db/migrations/202612150410_aum_access_grants.up.sql` (`aum_access_grants`, `aum_access_events`) | Basis of #1178 and of collaboration agreements |
| Owner-granted AumKeeper support access, scopes `info` and `catalog`, expiring, one active per business | Implemented | `db/migrations/202612160600_support_delegations.up.sql`; `api/handlers/support_access.go:29` | Scope allowlist enforced in the database |
| Standing delegation policy for Aum; high-authority actions always go to the owner | Implemented | `internal/services/delegation_service.go:41-42`; `internal/assistant/delegation.go:37` | "Aum recommends, humans approve" at runtime |
| Per-workspace audit trail, trigger based, append-only, at `/data/audit` | Implemented | `db/migrations/000048_audit_events.up.sql`; `internal/domain/audit.go`; `docs/commercial-policy-signoff.md` | Base for collaboration audit |
| Platform admin by `ADMIN_EMAILS`, not a workspace role, opens no business's records | Implemented | `internal/services/billing_service.go:140`; `docs/roles.md` | AumKeeper staff capacity |
| Customer promotional consent per channel, default no consent | Implemented | `internal/consent/consent.go` (#812) | Consumer consent; reused for AumGrowth repeat engagement |
| Public storefront `/shop/{slug}`, product pages, cart, guest pickup checkout | Implemented | `cmd/myapp/main.go:585-599` | AumMarket source listings and checkout handoff |
| Service quote requests `/shop/{slug}/ask` | Implemented | `cmd/myapp/main.go:603-607`; `db/migrations/202612201833_service_inquiries.up.sql`; PR #1202 | Service providers on AumMarket |
| Prepared store claimed by its owner by single-use link | Implemented | `api/handlers/owner_claim.go`; `api/handlers/admin_prospects.go:49` | Ownership verification for AumGrowth Day 1-3 |
| No public listing of stores; staff-only live store list | Approved and Implemented | PR #1243 (founder decision 15:07 CT, 20 Dec 2026); `GET /admin/stores/live.json` | AumMarket public directory needs a new decision |
| "Aum Influencer" as display identity for outside professionals; stored identifiers `specialist`, `specialist_id` unchanged | Approved | #1196 (founder approval 2026-12-20) | Name used here for the professional capacity |
| Aum Influencer registration and credential verification | Proposed (open PR) | PR #1222 (part of #1209), not merged | First capacity profile for a person with no business |
| Affiliate and referral programs | Proposed (documentation only) | `docs/rewards/README.md`: no offer, jurisdiction or rate approved | Any referral compensation goes through this process |

The existing model has the right grain: person, business, scope, time limit, owner consent, revocation, event log. It is one-directional (owner grants an outsider access into the owner's business). Two-party collaboration has no representation yet, which is conflict 1.

## 5. Identity and capacities

### 5.1 Principle

One person has one `users` row and signs in once. Everything they can do comes from capacities attached to that identity. A capacity is never inferred from behavior or profile text; it is granted, registered or verified, and each kind has its own record.

### 5.2 Capacity kinds

| Capacity kind | Record | State |
|---|---|---|
| Business role (owner, admin, member) | `workspace_members` | Implemented (one workspace per user until #468) |
| Store staff (PIN) | `staff` record plus store device session | Implemented |
| Outside professional with tool access (Aum Influencer) | `aum_access_grants` | Implemented; display name Approved (#1196) |
| Support access | `support_delegations` | Implemented |
| Platform administrator | `ADMIN_EMAILS` | Implemented |
| Professional profile | `influencers`, `influencer_credentials`, `influencer_verifications` | Proposed (PR #1222) |
| Culinary creator, producer or supplier profile | none yet | Proposed |
| Consumer account (saved preferences, history across shops) | none yet; consumers are guests and customer records belong to each workspace | Proposed |
| Referrer | none yet | Proposed |

### 5.3 New stakeholder types (Proposed)

**Option A, the stakeholder runs a business.** A chef selling meal kits, a farm selling produce, a wholesaler taking orders: each gets a workspace with an industry value and reuses catalog, storefront, orders, invoices and audit unchanged. Tenant isolation stays as it is. Needs #468 for anyone who also owns or works at another business.

**Option B, the stakeholder contributes but does not sell.** A recipe author licensing recipes, an accountant, an educator: a capacity profile on the user in the style of PR #1222, with no workspace.

Recommendation: one stakeholder profile model generalized from PR #1222 after its review, with classifications covering culinary creators and producers, not a table per type. This avoids the role duplication #1251 (AC01) warns against and the overlapping permission systems #1255 forbids. Decision D2.

### 5.4 Acting context (Proposed, part of #468)

The session carries one workspace today (`Account.Workspace`). With several capacities it needs an explicit "acting as" context, chosen by the person and stored in the session, never taken from a URL or page hint alone (`docs/aum-intelligence-design.md`). Authorization is re-read from the database on every request, as `Executor.dispatch` does (`internal/aum/executor.go:314-340`). Context changes are audited. Build this in #468, not here.

## 6. Collaboration agreements

### 6.1 Connections and agreements

- **Connection** (Proposed): a mutual, consent-based link meaning only that both parties agree to be contactable inside AumKeeper. No data access. Either side can end it.
- **Agreement** (Proposed): a scoped, time-limited arrangement on top of a connection. Only an agreement grants access. It follows the #1178 model: explicit consent, scope, expiry, visibility, immediate revocation, audit.

Discovery that creates connections is opt-in and owner-approved (#1217: no automatic outreach; Aum recommends, the owner approves).

### 6.2 Lifecycle (Proposed)

States: `draft`, `invited`, `accepted`, `active`, `suspended`, `revoked`, `expired`, `declined`.

1. **Invite.** One party drafts terms: parties, purpose, scopes from a fixed allowlist per type, shared objects, start and end, attribution, fulfillment responsibility, standard terms version. On the business side only the owner invites (admins if the founder allows: D4).
2. **Accept.** The other party sees the exact terms and accepts or declines. Acceptance binds to the version shown, as Aum approvals bind to an exact draft. A changed term is a new version needing new acceptance; agreements are never edited in place, matching the `aum_access_grants` rule.
3. **Active.** Access is checked on every request against the live row, as `PGStore.Access` does (`internal/aum/grants.go:158`), and shown as an active session to both parties (#1178 "visible session").
4. **Revoke.** Either party may revoke unilaterally, effective on the next request (#914, #1178). Shared published content is unpublished.
5. **Expire.** Every agreement ends. Keep the 30-day `MaxGrant` ceiling for agreements granting access into private records; longer terms only for sharing published content, with periodic reconfirmation (D5).

### 6.3 Agreement types (Proposed)

| Type | Parties | Grants | Initiative |
|---|---|---|---|
| Professional engagement | Aum Influencer and business | Named Aum tools through existing `aum_access_grants` | #1178, #1212 |
| Marketplace participation | Business and AumKeeper | Listing of allowlisted public fields | AumMarket AM01, AM06; AumGrowth AG02 |
| Growth program enrollment | Business and AumKeeper | 30-day program dates, consent, baseline, goals; no charge | AumGrowth AG01 |
| Recipe publication | Chef and store | Store shows a recipe version with attribution; chef sees linked products and aggregate attributed orders | AumChef AC04 |
| Prepared food or meal kit production | Chef and store or kitchen operator | Fulfillment and food-safety duties recorded per party | AumChef AC04, AC07 |
| Supply relationship | Supplier and store | Supplier sees purchase orders addressed to them; store sees supplier's published catalog | Purchasing (`cmd/myapp/main.go:890`) extended |
| Referral introduction | Referrer and business | Origin and milestones; no compensation | AumGrowth, AE-D20, #1255 |
| Food data review | Advisor and AumKeeper | Review queue for classification tags | AumFood AF06 |

### 6.4 Data model sketch (Proposed, subject to the conflict 1 review)

```
collaboration_agreements
  id, type, version, supersedes_id
  party_a_kind ('workspace'|'user'), party_a_id
  party_b_kind ('workspace'|'user'), party_b_id
  scopes text[]            -- CHECK against per-type allowlist, as support_delegations does
  terms_version text       -- counsel-approved standard terms version
  attribution text
  starts_at, expires_at    -- CHECK expires_at > starts_at
  state, invited_by, accepted_by, accepted_at, revoked_by, revoked_at
  aum_grant_id             -- professional engagements reference aum_access_grants

collaboration_shared_objects
  agreement_id, object_kind ('recipe'|'product'|'catalog'|...), object_id, owner_party

collaboration_events      -- append-only, visible to both parties
  agreement_id, actor_user_id, event, detail, created_at
```

Scope allowlists live in database CHECK constraints, so a Go bug cannot widen them. Professional engagements keep using `aum_access_grants` exactly as #1178 does; the new table references a grant and never replaces it. Referral introductions store only a reference to the unified attribution record (conflict 3).

## 7. Data-sharing boundaries and tenant isolation

### 7.1 Rules

1. **No cross-tenant reads of private records.** Existing isolation (PR #878, `docs/tenant-isolation-audit.md`, `TestRoleMatrix`) remains the base; nothing here relaxes a workspace filter.
2. **Share by publication, not by access.** What crosses a boundary is already public, or a snapshot its owner published for a named agreement. The receiver holds a reference to that version, not access to drafts.
3. **Field allowlists.** AumMarket indexes only allowlisted public fields (#1250 AM01, AM04): no costs, private inventory, customer, staff or supplier data.
4. **The owner owns their data.** One owning party per object; revocation or deletion propagates everywhere it is shared ("Stakeholders retain ownership").
5. **Aggregates, not rows.** Collaborators and referrers see counts and milestones, never customer identities, and only above a minimum count (D7).
6. **Consumer preferences stay with the consumer.** Dietary and cultural preferences (AumFood AF02) are optional and stay in the consumer's browser by default; saving them to an account is a founder decision (D12) and needs explicit, withdrawable consent (AE-D05 section 8). They are never shared with merchants as identity attributes. Religion is never inferred or stored.
7. **Platform staff see no private records** except through owner-granted support access (`docs/roles.md`). The AumGrowth command center (AG07) shows stages and aggregates only.
8. **Brand position.** Shared content appears under the merchant's brand, with AumKeeper identified as technology provider without dominating it (#1255).

### 7.2 Required negative tests (Proposed additions to the #140 matrix)

| Boundary | Required test |
|---|---|
| Agreement scope | A party cannot read or act outside its scopes; database state unchanged |
| Two-party isolation | Party A's grant to party B gives B nothing in A beyond scope, and gives A nothing in B |
| Revocation | After revoke, the next request is refused and shared content is unpublished |
| Version binding | Acceptance of version N does not authorize version N+1 |
| Marketplace allowlist | Index holds no field outside the allowlist; revoked listings disappear |
| Consumer preferences | No merchant query can read a consumer preference profile |
| Acting context | A request in one context cannot reach another context's records |
| Referral | Referrer sees milestones only; self-referrals and referrals by the business's own members are flagged |

## 8. Audit trail

- **Workspace audit (Implemented):** `audit_events` per workspace, append-only (`000048_audit_events.up.sql`).
- **Grant audit (Implemented):** `aum_access_events` records granted, revoked and used.
- **Collaboration audit (Proposed):** `collaboration_events`, visible to both parties, append-only: invite, accept, decline, version change, each use of a scope touching the other party's objects, suspension, revocation, expiry. Each party also sees its rows at `/data/audit`.
- **Retention (Proposed):** audit lasts while the workspace exists (`docs/commercial-policy-signoff.md`). Treatment of shared events after one party deletes its workspace is for counsel (D8).

## 9. How the initiatives use it

**AumMarket (#1250).** Listing requires a marketplace participation agreement started by the owner. The 20 Dec decision (PR #1243) is that stores are not listed publicly, so public AumMarket exposure is Blocked on a new founder decision on opt-in listing (D6); design and staging can proceed. Checkout hands off to the existing storefront or quote request (Implemented). Certification is never presented as regulatory approval.

**AumChef (#1251).** Chefs use Option A or B (5.3). Recipe publication and meal kit agreements carry attribution and revocation. Royalties and commissions are Blocked until founder financial approval (AC06, #1216); agreements record terms only and move no money. Food safety and licensing duties are recorded per party and flagged for counsel (AC07).

**AumFood (#1252).** Advisor review agreements for classification tags (AF06), and the consumer preference boundary (7.1 rule 6). Merchant-declared, reviewed and independently verified claims are distinguished (AF03).

**AumGrowth (#1254) and Operation Quiet Prosperity (#1255).** Enrollment in the 30-day program is a growth program enrollment agreement with dates, consent, baseline and goals, and no card or automatic charge. Early access and pricing notice rules stay in force (`internal/domain/early_access.go`, `docs/commercial-activation.md`). Day 1-3 ownership verification reuses `/claim/{token}` and two-factor sign-in. Day 4-7 distribution depends on D6. Marketing assets are owner-approved drafts; repeat engagement uses existing promotional consent (`internal/consent`). No paid marketing of any kind.

**Referrals (AE-D20, #1255).** A referral introduction records origin and milestones, transparent to the business and revocable by it, on the unified attribution system (conflict 3). Self-referrals, duplicates and orders failing genuineness checks are excluded. No referral compensation until the founder approves terms; the `docs/rewards/README.md` process (counsel, jurisdictions, approval records) applies first.

**Aum Influencers (#1196, #1209 to #1217).** Registration (PR #1222, Proposed) and scoped assignments over `aum_access_grants` (#1212, Proposed on Implemented grants). This is the part of collaboration that is purely #1178's model with no new trust boundary, so it can go first.

## 10. Migration path

| Phase | Work | Depends on | State |
|---|---|---|---|
| 0 | Architecture review of conflict 1; name owner of the unified attribution design (conflict 3); review PR #1222 | Founder or Big Cat I; independent reviewer | Proposed |
| 1 | #1178 consent-scoped access model delivered under Operation Aum Connect, on existing grants | #1178 | Proposed |
| 2 | Professional engagements for Aum Influencers (#1212) | Phase 1, PR #1222 | Proposed |
| 3 | Multiple businesses per login and acting context (#468) | none beyond review | Proposed |
| 4 | Unified attribution (prospect links #1180, referrals AE-D20, campaigns AG05) | Phase 0 | Proposed |
| 5 | Two-party agreements, shared objects and events, behind a flag, staging only; tests in 7.2 | Phases 0, 1, 3 | Proposed |
| 6 | Growth enrollment and referral introduction agreements (no money) | Phases 4, 5 | Proposed |
| 7 | Recipe publication pilot with consenting merchants on staging | Phase 5; AumChef recipe editor | Proposed |
| 8 | Marketplace participation and allowlisted index | Phase 5; D6 | Blocked on D6 |
| 9 | Supply relationship agreements | Phase 5 | Proposed |
| 10 | Any money terms (royalties, commissions, referral compensation) | Founder financial approval, counsel | Blocked |

None of these phases is inside the #1176 to #1181 target windows (conflict 2). No phase changes the Specialist plan, its billing identifiers, `aum_access_grants` semantics or existing customer records (#1196, #1212). Each follows AGENTS.md claim, review and LOCK rules.

## 11. Risks

- **A second permission system by accident.** All access goes through role, grant or agreement rows; no ad hoc flags.
- **Leakage through aggregates.** Minimum thresholds (D7).
- **Remote acquisition deadlines absorbing collaboration work, or the reverse.** Conflict 2.
- **Duplicate attribution data and conflicting counts.** Conflict 3.
- **Public listing against the current decision.** D6 first.
- **Referral abuse.** Checks in section 9; no compensation removes most of the incentive.
- **Legal exposure (IP licensing, food safety, liability, referral rules).** Standard terms reviewed by counsel; this document gives no legal advice.

## 12. Open questions and founder decisions

| ID | Question | Notes |
|---|---|---|
| D1 | Approve the business-to-business trust boundary for architecture review and name the reviewer | Conflict 1 |
| D2 | One generalized stakeholder profile (from PR #1222) or records per type | Recommendation: one profile |
| D3 | Owner of the unified attribution design covering #1180, AE-D20 and AG05 | Conflict 3 |
| D4 | May admins, not only owners, send and accept agreements | Today grants are owner-only (`grants.go:52`) |
| D5 | Maximum length of content-sharing agreements versus the 30-day access ceiling | Section 6.2 |
| D6 | May participating stores opt in to public listing (AumMarket, the public sitemap and search indexing), given PR #1243 | Blocks AumMarket public exposure, sitemap and search-index inclusion, and AumGrowth Day 4-7 distribution |
| D7 | Minimum count before attributed figures are shown to a collaborator or referrer | Privacy |
| D8 | Retention of shared-agreement events after one party deletes its workspace | Counsel |
| D9 | Standard collaboration terms (licensing, attribution, food safety, liability) | Counsel |
| D10 | Which stakeholder types AumTrust verifies before they may enter agreements | Certification framework |
| D11 | Referral compensation, if ever | Founder-reserved (#1255) |
| D12 | Do consumers get accounts in the MVP, or stay guests | Affects AumFood preference storage |
