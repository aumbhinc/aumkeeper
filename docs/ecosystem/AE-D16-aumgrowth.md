# AumGrowth Product Requirements

| Field | Value |
|---|---|
| Document ID | AE-D16 |
| Title | AumGrowth Product Requirements |
| Version | 0.1 draft |
| Revision date | 2026-12-21 |
| Responsible agent | Worker W3 (Operation Aum Ecosystem) |
| Approval status | Draft, awaiting founder approval |
| Related GitHub issues | #1254 (epic), #1255 (Operation Quiet Prosperity), #1253 (Operation Aum Ecosystem), #1250 (AumMarket), #1251 (AumChef), #1252 (AumFood), #1182 (Operation Aum Connect) and milestones #1176-#1181, #145 and PR #1082 (end of early access), #1086 and PR #1094 (pricing notice), PR #1195 (Customer Success Command Center), PR #1187 (first-sale tour), PR #1218 (onboarding journey), PR #1237 (Go Online email), #1196 and PR #1222 (Aum Influencer), #939 (growth funnel) |
| Canonical home | `docs/ecosystem/AE-D16-aumgrowth.md` in aumbhinc/aumkeeper |
| Open decisions and dependencies | Free-scope definition versus the existing Free plan and trial; enrollment eligibility; consent text (counsel); report contents and cadence; whether Aum Influencers may be assigned to merchants; AE-D17 (publication), AE-D20 (marketing and referrals), AE-D03 (AumMarket), AumTrust (ownership verification, certification); founder-reserved items in section 11 |

## 1. Status legend

**Implemented** (code on `main`, cited), **Approved** (founder approval cited), **Proposed**, **Blocked**. #1254 and #1255 approve the direction (a free 30-day growth program, zero paid marketing). Every AumGrowth slice is still written in #1254 as subject to audit and child issues, so each slice below is Proposed unless marked otherwise. No AumGrowth enrollment code exists on `main`.

Approved principles applied throughout (founder, #1255, 2026-12-20):

- Zero paid marketing: no paid search, paid social, paid endorsements, sponsorships, purchased traffic or paid lead generation. Labor, travel and infrastructure costs are tracked separately; zero paid marketing is not zero acquisition cost.
- Low profile until the founder declares significant traction. Market the stakeholders; prove their prosperity.
- No automatic charges, guaranteed sales, fabricated or self-funded orders, or pressure. Existing early-access and pricing-notice obligations stay in force. Existing pricing (`docs/production-configuration.md`) is unchanged.
- One architecture: AumKeeper, AumMarket, AumChef, AumFood, AumGrowth, Aum Influencers and Aum share one identity, one database and one permission system. AumGrowth adds no new app.

## 2. Problem and users

Small businesses do not adopt software for its features; they adopt it when it brings customers. AumKeeper can already put a store online in minutes, but an owner has no structured help getting the first genuine orders and no honest evidence of what the store produced. AumGrowth is a 30-day, opt-in, free program that activates a store, distributes it through organic channels, helps it win genuine orders, and ends with a verified growth report and a voluntary choice to continue.

| User | Need |
|---|---|
| Business owner | A working online store, real customers, honest numbers, no surprise bill |
| Platform staff (customer success) | See every enrolled store's stage and the next action |
| Aum Influencer (if approved) | Help an assigned merchant with consent |
| Founder | Evidence of merchant prosperity and of conversion, without paid marketing |

## 3. What already exists

| Capability | State | Evidence | AumGrowth use |
|---|---|---|---|
| Onboarding and business setup | Implemented | `api/handlers/onboarding.go`, `api/handlers/business_setup.go` | Day 1-3 |
| Staff-created unclaimed stores and owner claim by single-use link | Implemented | `api/handlers/admin_prospects.go:49`; `/claim/{token}`, `api/handlers/owner_claim.go`; owner review and activation `api/handlers/owner_activation.go` (#870) | Field-visit path: staff prepare, owner claims and approves |
| Go online | Implemented | `GoOnline`, `internal/repository/storefront_go_online.go:99`; email link flow in PR #1237 (open) | Day 1-3 activation |
| Storefront readiness checklist | Implemented | `LoadStorefrontReadiness`, `internal/repository/storefront_readiness.go:86` | Activation gate |
| Store Studio with SEO and promotion banner | Implemented | `internal/repository/storefront_publish.go`; `StoreSEO`, `internal/domain/store_theme.go:104`; `api/handlers/store_promo.go` | Day 4-7 and 15-21 |
| Storefront acceptance check | Implemented | `scripts/storefront-acceptance.sh` (`docs/deploy-smoke.md`) | Customer-eye verification of each enrolled store |
| Staff-only live store list and new-store check | Implemented | `LiveStores`, `internal/repository/storefront.go:99`; `/admin/stores/live.json` (#1243) | Command center input |
| Guest pickup orders, pickup queue, quote requests | Implemented | `cmd/myapp/main.go:593-612`; `api/handlers/service_inquiry.go` | Day 8-14 orders |
| Order channel (counter or online) | Implemented | Migration `202612112200_order_channel` | Attribution baseline |
| Sale reversal and refunds | Implemented | `ReverseSale`, `internal/repository/sale_reversal.go:44` | Refunds netted in reports |
| Profit estimate that refuses a figure when a cost is missing | Implemented | `ProfitSnapshot.GrossProfit`, `internal/repository/profit.go:9-20` | Contribution margin with unknown costs marked |
| Owner decision engine | Implemented | `api/handlers/owner_decision.go` | Owner approves Aum recommendations |
| Daily owner digest | Implemented | `internal/digest/digest.go` (#63) | Report delivery channel |
| Visit-to-paying funnel, first-party, no identifiers | Implemented | `internal/growth/journey.go`; `/admin/growth` (`cmd/myapp/main.go:1238`, #939) | Platform funnel; honours Do Not Track and GPC |
| Promotional consent gate for customer email | Implemented | `consent.Gate`, `internal/consent/consent.go:168-180` (#812) | Repeat-customer messages (AE-D20) |
| Free trial length 30 days; early access with no trial clock | Implemented | `domain.TrialLength`, `internal/domain/subscription.go:10`; `domain.EarlyAccess`, `internal/domain/early_access.go` | Must not be confused with the growth program (decision 1) |
| Pricing notice before pricing starts | Implemented (code); sending evidence in PR #1094 (open) | `internal/lifecycle/pricing_notice.go`; `domain.PricingStartsOn`, `internal/domain/pricing_notice.go:15` | Stays in force |
| Ending early access | Proposed | PR #1082 draft; conditions in `docs/commercial-activation.md` (Order 021) | Plan conversion is impossible while early access is on |
| Customer Success Command Center | Proposed | PR #1195 (open), `/admin/success` | AG07 extends it rather than building a second dashboard |
| First-sale tour; onboarding journey | Proposed | PRs #1187, #1218 (open) | Day 1-3 |
| Personalized prospect links with transparent analytics | Proposed | #1182, milestones #1176-#1181; `/connect` page PR #1183 (open) | Enrollment and referral links (AE-D20) |
| Aum Influencer registration | Proposed | PR #1222 (open) | AG07 assignments |

## 4. The 30-day program

| Days | Stage | Owner outcome | Exit evidence |
|---|---|---|---|
| 1-3 | Activate | Ownership verified, consent recorded, baseline captured, goals set, store online | Claimed workspace; enrollment record; baseline; readiness checklist complete; acceptance check passes |
| 4-7 | Distribute | Owner-shared links and QR codes to the merchant's own store; AumMarket listing and public sitemap entry are Blocked on a new founder opt-in decision ("no public listing of stores", PR #1243, 20 Dec 2026; AE-D07 D6) | QR codes downloaded; links issued; listing only after that decision |
| 8-14 | Genuine orders | First genuine customer orders or quote requests, fulfilled | Completed online orders not placed by owner, staff or AumKeeper |
| 15-21 | Optimize | Aum recommendations approved or declined by owner | Decision records |
| 22-30 | Report and choose | Verified growth report; voluntary continuation | Report delivered; owner's choice recorded |

The program is free. It ends on day 30 without any charge or automatic change of plan. Continuing means the owner chooses a plan through the existing billing flow, which today refuses orders while early access is on (`api/handlers/billing.go:103`).

## 5. Requirements

Slice IDs match #1254.

### AG01. Enrollment, consent and baseline (Proposed)

1. Audit onboarding, Store Studio, certification, customer success and billing; split child issues.
2. Enrollment is opt-in by the owner: start and end dates, program terms shown in plain language, consent checkbox with the text stored by version. No payment card collected.
3. Ownership verification before distribution: owner claim (`/claim/{token}`) or an AumTrust check; certification is not regulatory approval.
4. Baseline: the owner's own figures for the 30 days before (sales, online orders if any, average order) taken from AumKeeper records where they exist, otherwise owner-entered and labelled "owner-reported".
5. Goals: up to three owner goals in their words.
6. The page states what is free, how the program differs from the Free plan and the trial, and that the pricing notice rules apply. Wording for counsel and founder.

### AG02. Verified store publication and discovery (Proposed)

Owner-approved publication, eligible catalog sync, canonical pages, sitemap, AumMarket discovery and prompt unpublish, as specified in AE-D17 and AE-D03. Public sitemap entries and AumMarket listing are Blocked on the new founder opt-in decision (PR #1243; AE-D07 D6); owner-shared links and QR codes are not. No separate publication path for enrolled stores.

### AG03. Organic marketing engine (Proposed)

Owner-approved campaign drafts, QR codes, share links, local landing pages, social and email assets, recipe and meal-kit collections, as specified in AE-D20. External channels only with authorization. No unsolicited messaging, fake reviews or ad spend.

### AG04. First-order activation (Proposed)

1. Funnel per store: published, first visit, first cart, first order or quote, first fulfilled order.
2. Merchant notifications for new orders and quotes reuse the existing pickup alert and quote alerts (PR #1221).
3. No-order diagnosis on day 10: Aum checks readiness, published count, prices, pickup hours, visits, and recommends one next action for owner approval.
4. **Genuine orders only.** Orders placed by the owner, staff, platform staff, Aum Influencers assigned to the store, or with a test flag, are excluded from organic counts. Detection: signed-in session at checkout, known staff contact, platform staff addresses, repeated identical contact with refunds. Excluded orders are still recorded, just not counted.
5. AumKeeper never places, funds or subsidises orders.

### AG05. Attribution and economics (Proposed)

1. Per enrolled store: visits, orders, completed sales, refunds, direct product cost, fulfilment cost (owner-entered), discounts, any marketing cost (expected zero), contribution margin.
2. Contribution margin = completed sales - refunds - product cost - fulfilment cost - discounts - marketing cost. When any cost is unknown, show "unknown" for margin and list what is missing (rule of `ProfitSnapshot.GrossProfit`).
3. Two separate revenue lines: **attributed** (orders carrying a growth campaign marker or AumMarket source) and **incremental** (only claimed when compared against the baseline with a stated method). Default label is attributed; incremental is shown only with its method and caveats.
4. Privacy: first-party markers, aggregate figures, no customer identities in reports.

### AG06. Owner reports and voluntary conversion (Proposed)

1. Reports on days 7, 14, 21 and 30, in-app and through the existing digest email if the owner opts in.
2. Day-30 report: visits, genuine completed orders, attributed sales, refunds, costs, discounts, contribution margin, repeat customers, referral conversions, owner satisfaction (owner's own rating), and comparison with baseline without causal claims.
3. Aum recommendations require owner approval; offers (discounts, bundles) are owner-created.
4. Continuation is voluntary. No guaranteed orders or revenue, no countdown pressure, no surprise billing. Plan prices are the existing ones; while early access is on, no plan can be ordered.

### AG07. Admin growth command center (Proposed; build on PR #1195)

1. Extend the Customer Success Command Center (PR #1195) and `/admin/growth` rather than adding a dashboard: stages enrollment, publication, campaign, first order, fulfilment, net contribution, retention, conversion.
2. Platform admins only. Shows store slug and stage, not customer data.
3. Aum Influencer assignment to a merchant only with the merchant's consent and the influencer's availability; scoped and expiring like support access (`api/handlers/support_access.go`). Blocked until AE-D07 and PR #1222.
4. Field-visit cost log: staff labor hours, travel and infrastructure, kept separately from marketing spend.

### AG08. Pilot (Proposed)

Staging, then consenting eligible merchants after founder approval. Test search, attribution, tenant isolation, consent, refunds, cancellation, accessibility and onboarding regression. Targets set after baseline. Feature flag and rollback. The first live merchant activation (#1198) and existing customer activation remain protected priorities: no change to their flows without the owning session.

## 6. Data model sketch (Proposed)

```
growth_enrollments
  id; workspace_id; started_on; ends_on; status (active|completed|withdrawn)
  consent_text_version; consented_by; consented_at
  goals jsonb; ownership_verified_by (claim|aumtrust); continuation (null|continued|declined)

growth_baselines
  enrollment_id; period_start; period_end; source (records|owner_reported); metrics jsonb

growth_reports
  id; enrollment_id; day (7|14|21|30); generated_at; metrics jsonb; delivered_at

growth_order_flags
  workspace_id; order_id; excluded_reason (owner|staff|platform|influencer|test|suspected)

acquisition_cost_log      (platform level)
  id; workspace_id (nullable); kind (labor|travel|infrastructure|other); amount_cents; note; recorded_by
```

## 7. Permissions and tenant isolation

| Action | Owner | Admin | Member | Platform admin | Aum Influencer (assigned) |
|---|---|---|---|---|---|
| Enroll, withdraw, set goals | yes | no | no | no | no |
| See reports | yes | yes | no | stage only | Decision needed, aggregates only |
| Approve recommendations and offers | yes | no | no | no | no |
| Log acquisition cost | no | no | no | yes | no |

Reports are computed inside the workspace. The command center reads stage summaries, not records. Negative tests for cross-workspace report access.

## 8. Privacy

Customer identities never leave the merchant's workspace. Reports use aggregates. Visit counting follows `internal/growth` (no cookie, no identifier, Do Not Track and GPC honoured). Consent text is versioned. Counsel reviews program terms.

## 9. Non-goals

Paid acquisition of any kind; guaranteed results; automatic billing; AumKeeper-funded orders; new pricing; public brand campaigns (founder-reserved); a separate growth app or database.

## 10. Acceptance tests

1. Enrollment cannot start without owner consent; no card field exists.
2. Day 30 ends the program with no billing change.
3. Orders by owner, staff, platform staff or test flag are excluded from genuine counts.
4. Unknown fulfilment cost makes margin "unknown" with the missing item named.
5. Report labels revenue "attributed" unless an incremental method is attached.
6. Command center shows no customer names or contacts.
7. Withdrawal stops distribution (listing, QR markers stay resolvable to the store only if it is still published).
8. Existing early-access refusal of plan orders still holds.

## 11. Founder-reserved decisions

1. Exact free scope and relation to the Free plan and trial.
2. Eligibility criteria for enrollment.
3. Any offer, discount or incentive beyond the free program.
4. Aum Influencer assignment and any compensation (none implied).
5. End of the low-profile period; public campaigns; production launch.
6. Owner opt-in to public listing, sitemap and search indexing (PR #1243; AE-D07 D6). Day 4-7 public distribution stays Blocked until decided; owner-shared links and QR codes are unaffected.
7. Pricing and billing changes (none proposed). The 100 paying Intelligent businesses target informs planning only.

## 12. Dependencies

AE-D17 (publication); AE-D20 (marketing, referrals, links from #1182); AE-D03 (AumMarket); AumTrust (ownership verification, certification); AE-D07 (stakeholder collaboration under Operation Aum Connect, #1182); PR #1195, #1221, #1237, #1082 and #1094 for the pieces they carry; architecture review before implementation.
