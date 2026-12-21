# Engineering Milestones and Implementation Roadmap

| Field | Value |
|---|---|
| Document ID | AE-D10 |
| Title | Engineering Milestones and Implementation Roadmap |
| Version | 0.1 draft |
| Revision date | 2026-12-21 |
| Responsible agent | Worker W3 (Operation Aum Ecosystem) |
| Approval status | Draft, awaiting founder approval |
| Related GitHub issues | #1253, #1255, #1254, #1250, #1251, #1252, #1182 and #1176-#1181, #1243, #1198, #140, #1164 / PR #1174, #1158 / PR #1161, PR #1195, PR #1208, PR #1221, PR #1222, PR #1256 (specs) |
| Canonical home | `docs/ecosystem/AE-D10-roadmap.md` in aumbhinc/aumkeeper |
| Open decisions and dependencies | Every milestone depends on architecture review and on the founder decisions listed per milestone and in section 4. Specs: AE-D03, AE-D04, AE-D05, AE-D07, AE-D16, AE-D17, AE-D20 |

## 1. How to read this roadmap

- Every slice named here is **Proposed** in its source spec. This roadmap approves nothing and schedules nothing. It gives no calendar dates, only order and rough size.
- **Ordering rule.** Milestones are ordered first by dependency, then by first-revenue value under Operation Quiet Prosperity (#1255). Merchant activation, store publication, organic discovery and the 30-day programme come before depth in chef and food features.
- **Sizes.** S is one small PR or a few small ones. M is several PRs touching one area. L spans several areas or needs a new trust boundary.
- **Protected work.** The first live merchant and existing customer activation (#1198) and the first-sale golden path keep priority. No milestone changes pricing, billing or early access.
- **Governance.** Each slice becomes a child issue. Each follows the AGENTS.md rules: claim, independent review, green CI, LOCK, production check. Each new feature sits behind a flag that is off by default, with staging proof first.
- **Slice IDs.** IDs refer to the source specs:
  - AM: AE-D03
  - AC: AE-D04
  - AF: AE-D05
  - D07 phase: AE-D07 section 10
  - AG: AE-D16
  - AE-D17 sections by number
  - OM: AE-D20

## 2. Milestone overview

| # | Milestone | Size | Gate to start |
|---|---|---|---|
| M0 | Architecture review and founder decisions | S | Founder or Big Cat I names reviewers |
| M1 | Foundations first | M | M0 review of data model |
| M2 | Merchant activation and 30-day enrollment | M | M1 (part), founder decisions on free scope |
| M3 | Owner-approved store publication and organic search | M | M1 |
| M4 | Unified attribution and growth economics | M | #1180 link system, M0 attribution owner |
| M5 | Organic marketing and consented repeat messages | M | M1 consent wiring, M4 for links |
| M6 | AumMarket certified discovery | L | New founder opt-in decision, AumTrust criteria, M3 |
| M7 | Collaboration foundations | L | M0 conflict 1 review |
| M8 | AumFood factual layer | L | Counsel on allergens, nutrition source |
| M9 | AumChef recipes and store collaboration | L | M7, M8 |
| M10 | Traditional classifications, presets and calendars | M | Advisors named, M8 |
| M11 | Money terms | n/a | Blocked: founder financial approval and counsel |

## 3. Milestones

### M0. Architecture review and founder decisions (S)

**Slices**
- Independent architecture review of the publication projection (AE-D17 section 5).
- Review of the two-party trust boundary (AE-D07 conflict 1; D07 phase 0).
- The founder names one owner for the unified attribution design (AE-D07 conflict 3, decision D3).
- Review of PR #1222 (Aum Influencer registration and `RequireSignedIn`).
- Each spec is split into nonduplicative child issues.

**Prerequisites**
- Reviewers named.
- Specs merged as documentation (PR #1256).

**Acceptance evidence**
- Review comments recorded on the child issues.
- Decision register entries for the topics in section 4.
- No code.

### M1. Foundations first (M)

These close the gaps found while writing the specs. Each is small and useful on its own.

**Slices**
1. **Wire consent capture.** `consent.Store.Grant` exists (`internal/consent/consent.go:75`), but no handler calls it. Add recording at the counter and an unticked opt-in at online checkout (OM03), with versioned consent text. Counsel reviews the wording.
2. **Structured, owner-confirmed address fields.** Add city and ZIP to the storefront, with optional coordinates (AM02.2). Today the pickup address is free text and only `Workspace.State` is structured.
3. **One public-field allowlist function** with a snapshot test that fails when a new column appears (AM01.5, AE-D17 section 5.5).
4. **`public_listings` projection and reconciler.** Event writes come from the existing publishing functions. The table is rebuildable and fails closed (AE-D17 section 5, AM04). It is one table, called `market_listings` in AE-D03.
5. **Sitemap index.** Convert the static `/sitemap.xml` (`cmd/myapp/main.go:534`) to an index that can include generated shop sitemaps. No shop is included until the founder decides on owner opt-in to public listing (PR #1243; AE-D07 D6); M3 approval alone is not enough.
6. **Certification record shell.** Add a `store_certifications` table with states and expiry. AumTrust owns it. No certification is issued until the criteria are approved.
7. **Genuine-order exclusion flags.** Record orders placed by the owner, staff, platform staff, assigned helpers or test flags as excluded (AG04.4, OM07.2).
8. **Review and land the dependency PRs owned by other sessions.** This milestone does not rebuild them:
   - #1174, age restriction
   - #1161, made-to-order items
   - #1221, quote alerts
   - #1208, branded store 404

**Prerequisites**
- M0 data model review.
- Counsel on the consent wording (for slice 1 only).

**Acceptance evidence**
- Migrations with down files.
- Tenant-isolation tests added to the #140 matrix (AE-D17 section 9).
- An allowlist snapshot test.
- The reconciler test deletes a row whose source became ineligible.
- The first-sale golden path timing is unchanged.

### M2. Merchant activation and 30-day enrollment (M)

**Slices**
- AG01: enrollment, consent, baseline and goals, with no card.
- AG04: first-order funnel, no-order diagnosis, genuine-order counting.
- AG06: reports on days 7, 14, 21 and 30, using in-app reports and the existing digest.
- AG07: command center, extending PR #1195 and `/admin/growth`. Influencer assignment waits for M7.
- AG08: staging pilot.

**Prerequisites**
- M1 slices 7 and 8.
- Founder decisions on free scope versus the Free plan and trial, eligibility, and consent text.
- PR #1195 merged or superseded by its owner.

**Acceptance evidence**
- AE-D16 section 10 tests.
- No billing change at day 30.
- The early-access refusal of plan orders still holds.
- The command center shows no customer data.

### M3. Owner-approved store publication and organic search (M)

**Slices**
- AE-D17 L1: ownership-verification gate; owner-shared links to the merchant's own store.
- AE-D17 section 6: canonical URLs and owner-previewed JSON-LD on the store's own pages.
- **Blocked:** AE-D17 L2 search indexing and any public shop sitemap entry, until a new founder opt-in decision ("no public listing of stores", PR #1243, 20 Dec 2026; AE-D07 D6).
- AE-D17 section 7: withdrawal triggers and 410/404 behaviour.
- AM06.5: QR codes and share links that encode canonical URLs. Campaign markers are added in M4.

**Prerequisites**
- M1 slices 3 to 5.
- For L2 only: the new founder opt-in decision above, then whether L2 needs certification. The recommendation is ownership verification only.
- Founder decision on withdrawal targets.
- Founder decision on the wording of the AumKeeper attribution line.

**Acceptance evidence**
- AE-D17 section 10 tests.
- A withdrawal-latency measurement recorded.
- Preview pages stay `noindex`.
- No private field in the sitemap or JSON-LD.
- A customer-eye check using `scripts/storefront-acceptance.sh`.

This serves AumGrowth Days 4-7 through owner-shared links and QR codes, without public listing.

### M4. Unified attribution and growth economics (M)

**Slices**
- D07 phase 4, an attribution design used by all three consumers:
  - prospect links (#1180)
  - referrals (OM05 to OM07)
  - campaigns (AG05)
- AM08: owner analytics.
- AG05: contribution margin, with unknown costs marked using the `ProfitSnapshot` rule.

**Prerequisites**
- The personalized link system planned in Operation Aum Connect (#1182, milestone #1180). No second link system is built.
- An attribution owner named in M0.
- Founder decision on the minimum count before figures are shown (AE-D07 D7).

**Acceptance evidence**
- One link table and one attribution table exist.
- Self-referral and staff orders are excluded.
- Refunds are deducted.
- Reports label revenue "attributed" unless an incremental method is attached.
- No personal data in attribution events.

**Blocked** until the #1180 link service exists.

### M5. Organic marketing and consented repeat messages (M)

**Slices**
- OM01: Aum campaign drafts, approved through the owner decision engine.
- OM02: publication surfaces. External channels wait for AE-D17 L4 authorization.
- OM04: promotional email through `consent.Gate` with a frequency cap.
- AG03: QR flyers and local landing copy.

**Prerequisites**
- M1 slice 1 (consent wiring).
- M3 (canonical pages).
- M4 for campaign markers. Drafts and sends can begin without M4, but they are not attributed.
- Founder decision on the frequency cap.
- Founder decision on whether admins may approve campaigns.
- Counsel on messaging rules.

**Acceptance evidence**
- AE-D20 section 11 tests.
- No send happens without an owner decision record.
- A promotional message to a customer without consent is refused and counted.
- Staging redirect verified.

### M6. AumMarket certified discovery (L)

**Slices**, in this order:
1. AM01: criteria application, participation approval.
2. AM04: listing synchronization.
3. AM03: search, using full-text and `pg_trgm` on the projection.
4. AM02: directory.
5. AM05: handoff to the store.
6. AM09: admin, reports, emergency unpublish.
7. AM07: Aum discovery.
8. AM10: staging pilot.

Restaurant menus wait for PR #1161. Restricted categories stay excluded.

**Prerequisites**
- **A new founder opt-in decision for public listing.** PR #1243 built the live-store list as staff-only, and `LiveStores` (`internal/repository/storefront.go:99`) records that stores are not listed publicly. Public cross-store listing is therefore a new exposure. It needs an explicit founder decision (AE-D07 D6) before any AumMarket page goes public, even on staging with real merchants.
- AumTrust certification criteria approved.
- M3 complete.
- Founder decisions on:
  - the `/market` path
  - plan-tier requirement
  - ranking policy
  - geocoding provider or ZIP-only distance

**Acceptance evidence**
- AE-D03 section 9 tests.
- Zero private-data leakage in the snapshot tests.
- Withdrawal within the measured target.
- Checkout and quote handoff stay bound to one store.
- Accessibility pass.

### M7. Collaboration foundations (L)

**Slices**
- D07 phase 1: the #1178 consent-scoped access model on existing grants.
- D07 phase 2: Aum Influencer engagements (#1212) after PR #1222.
- D07 phase 3: multiple businesses per login (#468).
- D07 phase 5: two-party agreements behind a flag, on staging only.

**Prerequisites**
- M0 review of the business-to-business trust boundary (AE-D07 conflict 1).
- Founder decisions:
  - D2: one stakeholder profile
  - D4: admin rights
  - D5: agreement length
  - D10: verification by stakeholder type
- None of this is pulled into the #1176-#1181 target windows (AE-D07 conflict 2).

**Acceptance evidence**
- The negative tests in AE-D07 section 7.2.
- An audit trail for every agreement transition.
- The Specialist plan and `aum_access_grants` semantics are unchanged.

### M8. AumFood factual layer (L)

**Slices**
- AF01: versioned ontology, allergens and nutrition reference.
- AF03: ingredient matching, owner-confirmed allergens, fail-closed strict filters, the "filters never promise safety" notice.
- AF02, neutral part only: diet and allergen filters, with preferences stored in the browser by default.
- AF04 search part: dietary filters in AumMarket.

**Prerequisites**
- Counsel on the allergen list, notices and privacy.
- Founder choice of nutrition source and licence.
- A qualified food-safety or nutrition advisor named (AF06).
- M6 for the cross-store filters. Filters for a single store can come first.

**Acceptance evidence**
- AE-D05 tests 1 and 4 to 8, plus test 10.
- No generated "safe" or "allergen-free" text.
- Confirmations are audited and expire when a product changes.

### M9. AumChef recipes and store collaboration (L)

**Slices**
- AC01: chef capacity, reusing the PR #1222 profile.
- AC02: recipe editor and versions.
- AC03: recipe pages and store links.
- AC05: costing, with no margin shown when a cost is unknown.
- AC04: owner-approved collaborations.
- AC07: food safety and IP moderation.
- AF04.1-2: recipe and kit tags computed from ingredients, chef and store confirmation, revalidation on change (AE-D05 test 11).
- AC08: staging pilot. This corresponds to D07 phase 7.

**Prerequisites**
- M7 (capacities and agreements).
- M8 (ingredients and allergens).
- M3 (publication).
- Founder decisions:
  - chef as an Aum Influencer classification or a separate capacity
  - admin approval rights
  - recipe licence terms (counsel)
  - food-sale eligibility (counsel, AumTrust)
- PR #1161 for prepared dishes.

**Acceptance evidence**
- AE-D04 section 9 tests.
- No store cost is visible to a chef.
- Withdrawal removes the recipe page and listing within the target.

### M10. Traditional classifications, presets and calendars (M)

**Slices**
- AE-D05 Layer B: rasa, guna, virya, ritu and dosha tags, each with required provenance and the visible "traditional, not medical advice" note.
- AF02 presets: named, customizable, never inferred.
- AF05: opt-in cultural and seasonal collections.

**Prerequisites**
- M8.
- Cultural advisors from each tradition named by the founder.
- The founder approves the cited sources and preset names.
- The privacy decision on account-saved preferences (AE-D07 D12).
- The halal and kosher presets wait for AumTrust certificate checks.

**Acceptance evidence**
- AE-D05 tests 1 to 3, 9 and 10.
- A database constraint refuses tags without provenance.
- The default UI shows no traditional tags and hides nothing.

### M11. Money terms (Blocked)

**Slices**
- AC06: royalty and commission ledger application.
- OM08: referral compensation.
- D07 phase 10.
- Aum Influencer earnings (#1216).

**Prerequisites**
- Founder financial approval.
- Counsel.

M4 ledgers let terms apply later without changing recorded history.

## 4. What must not start before founder decisions

| Topic | Blocks | Source |
|---|---|---|
| Public listing opt-in: the founder decided "no public listing of stores" (PR #1243, 20 Dec 2026); a new decision is needed | Any public sitemap entry or search indexing (AE-D17 L2, M3); all public AumMarket pages (M6); AumGrowth distribution through AumMarket | AE-D03, AE-D07 D6 |
| Certification criteria, expiry, appeal, badge wording | AM01 certification, AM09, AE-D17 L3 | AE-D03, AE-D17 |
| Free scope of the 30-day programme versus the Free plan and trial; eligibility | AG01 enrollment | AE-D16 |
| Owner of the unified attribution design | M4 | AE-D07 D3 |
| Business-to-business trust boundary approval | M7, M9 | AE-D07 conflict 1 |
| Chef capacity model; recipe licence | M9 | AE-D04 |
| Allergen list, notices and nutrition source (with counsel) | M8 | AE-D05 |
| Traditional sources, advisors and preset names | M10 | AE-D05 |
| External channels during the low-profile period | AE-D17 L4, OM02 external posting | AE-D17, AE-D20 |
| Message frequency cap; admin approval rights | M5 sending | AE-D20 |
| Any fee, commission, royalty, referral reward or plan-tier requirement | M11; AM01.6 | #1255 founder-reserved |
| Production enablement of any flag; end of the low-profile period | Every milestone's production switch | #1255 |

## 5. Cross-cutting acceptance for every milestone

- Tenant-isolation negative tests are added to `docs/tenant-isolation-audit.md` and pass in CI.
- No regression to the first-sale golden path or to any live merchant store.
- Accessibility pass on every new public page.
- Every feature has a flag and a rollback, and is proven on staging before any production request.
- No paid marketing anywhere: no ad tags on merchant or marketplace pages.
