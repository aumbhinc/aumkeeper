# Organic Marketing and Referral Architecture

| Field | Value |
|---|---|
| Document ID | AE-D20 |
| Title | Organic Marketing and Referral Architecture |
| Version | 0.1 draft |
| Revision date | 2026-12-21 |
| Responsible agent | Worker W3 (Operation Aum Ecosystem) |
| Approval status | Draft, awaiting founder approval |
| Related GitHub issues | #1255 (Operation Quiet Prosperity), #1254 (AumGrowth, AG03, AG05), #1182 (Operation Aum Connect) and milestones #1176, #1177, #1178, #1179, #1180, #1181; PR #1183 (`/connect`), #1250 (AumMarket AM06, AM08), #1251 (AumChef), #1196, PR #1200 and PR #1222 (Aum Influencer), #1216 (AI01-8 earnings, needs separate financial approval), #812 (promotional consent), #371 (rewards program review), #939 (growth funnel) |
| Canonical home | `docs/ecosystem/AE-D20-organic-marketing-referrals.md` in aumbhinc/aumkeeper |
| Open decisions and dependencies | Referral compensation (founder-reserved; none in this design); link system delivered by #1182; first external channels; consent capture points; counsel review of messaging and referral terms; AE-D16, AE-D17, AE-D03, AE-D07 |

## 1. Status legend and principles

**Implemented** (code on `main`, cited), **Approved** (founder approval cited), **Proposed**, **Blocked**.

Approved principles (founder, #1255, 2026-12-20):

- Zero paid marketing: no paid search, paid social, paid influencer endorsements, sponsorships, purchased traffic or paid lead generation.
- Growth through field visits, organic search, voluntary referrals, merchant-approved content, QR codes, community relationships and educational resources.
- Market the stakeholders; prove their prosperity. Merchant brand first; AumKeeper named transparently as the technology provider.
- Referrals are transparent and track origin, introductions, activation and genuine orders; spam, fake reviews and artificial transactions are prevented; no referral compensation without founder-approved terms.
- "Aum recommends. Humans approve."

## 2. Scope

Three capabilities, each reusing existing infrastructure:

1. **Campaign recommendations**: Aum drafts merchant marketing (store stories, product and recipe highlights, QR flyers, local landing copy); the owner approves before anything is published or sent.
2. **Consented repeat-customer messages**: merchants message their own customers only with recorded promotional consent.
3. **Referral attribution**: transparent tracking of who introduced a merchant or customer, with anti-fraud rules and no compensation.

## 3. What already exists

| Capability | State | Evidence | Use |
|---|---|---|---|
| Promotional consent per customer and channel (email, SMS), default no consent | Implemented | `internal/consent/consent.go` (#812): `Store.Grant`, `Withdraw`, `Unsubscribe`, `Get` (lines 75-147) | Every repeat-customer message checks it |
| Consent-enforcing send gate | Implemented | `consent.Gate.Send`, `consent.go:168-180`: transactional passes; promotional only with granted, unwithdrawn email consent, to the customer's own address, with unsubscribe link appended | The only path for promotional email |
| One-click unsubscribe | Implemented | `GET/POST /unsubscribe/{token}`, `cmd/myapp/main.go:571-572`; `api/handlers/unsubscribe.go` | Reused as is |
| Message categories (transactional, promotional) | Implemented | `mail.Category`, `internal/mail/mailer.go:27-37` | Campaign messages are `Promotional` |
| Mailer with staging redirect | Implemented | `internal/mail/mailer.go`, `internal/mail/staging.go` | Staging never reaches real customers |
| UI to record a customer's consent at counter or checkout | Proposed | `Grant` exists but no handler calls it (only `unsubscribe.go` and `main.go` reference the package) | Needed before any campaign email |
| Promotional campaign sender | Proposed | None on `main` | RM slices below |
| Owner decision engine | Implemented | `api/handlers/owner_decision.go`; owner-only | Approval of Aum campaign drafts |
| Aum delegation policy: high-authority actions always need owner approval | Implemented | `ActionPolicy.Authorize`, `internal/assistant/delegation.go:37` (`docs/roles.md`) | Sending to customers is high-authority |
| Store promotion banner | Implemented | `api/handlers/store_promo.go` (#929) | On-store campaign surface |
| Store SEO fields | Implemented | `StoreSEO`, `internal/domain/store_theme.go:104` | Organic search copy |
| First-party journey counts, no identifiers, Do Not Track and GPC honoured; sign-up entry page on the user row | Implemented | `internal/growth/journey.go:1-11`, `RecordSignupEntry` (`journey.go:136`) | Attribution must keep this privacy level |
| Personalized prospect links with transparent analytics | Proposed | Planned in Operation Aum Connect #1182 ("personalized prospect links with transparent analytics"), milestones #1176-#1181; the public `/connect` page is PR #1183 (open) | **The single link system for referrals and campaigns** (section 6) |
| Aum Influencer registration | Proposed | PR #1222 (open); terminology PR #1200 (open); identity approved by the founder on #1196 | Referrer identity for professionals |
| Aum Influencer earnings | Blocked | #1216 "needs separate financial approval" | No compensation in this design |
| Draft referral, affiliate and loyalty terms | Proposed (internal draft, unapproved) | `docs/rewards/` (#371), marked "No offer, jurisdiction or rate is approved" | Not used; no figures from it are adopted here |

## 4. Campaign recommendations (Proposed)

### OM01. Aum campaign drafts

1. Inputs: the merchant's own published catalog, Store Studio content, approved recipes (AE-D04), seasonal collections the merchant opted into (AE-D05), and the merchant's own sales patterns read inside the workspace.
2. Profit-aware: Aum does not recommend promoting an item whose margin is unknown or negative without saying so; discounts are shown with their margin effect using the `ProfitSnapshot` rule (no figure when cost is unknown).
3. Outputs are drafts only: store story text, product highlight, QR flyer (AE-D03 AM06), local landing page copy, social post text, email text.
4. Every draft goes to the owner decision engine. Nothing is published, posted or sent without an explicit owner approval of that specific draft. Aum cannot widen its own delegation (`internal/services/delegation_service.go:41-42`).
5. Content rules: no invented facts, prices, availability, testimonials, reviews, certifications or health claims; dietary and traditional claims follow AE-D05; merchant brand first; "Powered by AumKeeper" small and optional within founder-approved wording.

### OM02. Publication surfaces

1. On-store: promotion banner, featured collections, Studio content (existing publish and rollback).
2. Printed: QR codes and flyers the owner downloads and uses in person.
3. Organic search: store pages and structured data through AE-D17. Listing stores in the public sitemap or any search index is **Blocked** until the founder decides on owner opt-in to public listing (PR #1243; AE-D07 D6).
4. External channels: only per-channel merchant authorization (AE-D17 L4). AumKeeper posts nothing in a merchant's name without a specific approval of that post. No paid, boosted or sponsored posts.

## 5. Consented repeat-customer messages (Proposed)

### OM03. Consent capture

1. Counter: staff ask and record consent per channel with source "counter" through `consent.Store.Grant`.
2. Online checkout: an unticked opt-in box with plain wording; source "checkout".
3. Never pre-ticked, never inferred from a purchase, never bought or imported from a list without documented consent (imports default to no consent).
4. Consent text versioned; counsel reviews wording, including CAN-SPAM and SMS rules (SMS sending is out of MVP scope).

### OM04. Sending

1. Owner composes or approves an Aum draft, chooses an audience from the workspace's own customers (for example "customers who bought in the last 90 days"), sees the count of consented recipients, and sends.
2. Every message goes through `consent.Gate.Send` with `mail.Promotional`; refused recipients are skipped and counted.
3. Frequency cap per customer (proposed at most 2 promotional messages per 30 days per store; Proposal, needs founder approval).
4. Sender identity is the merchant; reply-to is the merchant's contact email.
5. Staging uses the existing redirect so no real customer is reached.
6. AumKeeper never messages a merchant's customers on its own behalf and never pools customers across merchants.

## 6. Referral attribution (Proposed)

### OM05. One link system

Referral links, campaign links and QR markers **reuse the personalized prospect links planned in Operation Aum Connect (#1182, milestones #1176-#1181)**. This design does not create a second link, code or tracking system. Where #1182 has not yet delivered the link service, referral attribution is **Blocked** on it; AumGrowth and AumMarket QR codes may encode the canonical URL with a campaign marker issued by the same service once it exists.

Required properties of that link service, offered as input to #1182, not as a parallel build:

1. A link identifies its issuer (founder, staff, Aum Influencer, merchant or customer) and purpose (prospect introduction, merchant campaign, customer referral), never the recipient's personal data.
2. Transparent analytics: the issuer sees aggregate counts (opened, signed up, activated, first genuine order); the recipient sees who referred them before acting.
3. First-party, no third-party cookies; honours Do Not Track and GPC like `internal/growth`; marker carried to sign-up (as `signup_entry` is today) or to the store's checkout or quote.
4. Revocable and expiring.

### OM06. What is tracked

| Referral type | Origin | Introduction | Activation | Genuine outcome |
|---|---|---|---|---|
| Merchant referral (someone introduces a business to AumKeeper) | Link issuer | Link opened | Workspace created and claimed, store live | First genuine completed online order; later, voluntary paid plan |
| Customer referral (a customer shares a store) | Store and campaign marker | Store visit | n/a | Completed order, net of refunds |
| Professional introduction (Aum Influencer, once PR #1222 lands) | Influencer link | Opened | Owner-consented engagement | Owner-confirmed outcome (AI01-5, #1213) |

### OM07. Anti-fraud rules

1. Self-referral excluded: same user, same workspace, shared email or phone, or related accounts under common control.
2. Only genuine completed orders count, with the AE-D16 AG04 exclusions (owner, staff, platform staff, assigned influencers, test orders); refunded or reversed orders are deducted.
3. Rate limits on link creation and on sign-ups per link; anomaly flags for bursts, repeated contacts, or sign-ups that never activate.
4. No incentivised reviews, no fake reviews, no review markup (no review system exists).
5. No spam: links may be shared personally; bulk unsolicited messaging with a link voids its attribution and can suspend the issuer.
6. First valid link wins; one attribution per merchant or order; disputes reviewed by platform staff with an audit trail.

### OM08. No compensation

No commissions, discounts, points, payouts or other benefits are attached to referrals until the founder approves terms and counsel reviews them (#1255; Aum Influencer earnings #1216 needs separate financial approval). The internal drafts in `docs/rewards/` are unapproved and not adopted. The attribution ledger is designed so terms could be applied later without changing what was recorded.

## 7. Data model sketch (Proposed)

```
links                       (owned by the #1182 link service; shown for reference)
  id; token; issuer_user_id; issuer_kind; purpose; workspace_id (nullable)
  created_at; expires_at; revoked_at

attribution_events
  id; link_id; kind (opened|signed_up|activated|order_completed|refunded)
  workspace_id (nullable); order_id (nullable); occurred_at; excluded_reason (nullable)

campaign_drafts             (per workspace)
  id; workspace_id; kind; body; created_by (aum|user); decision_id (owner decision)
  status (draft|approved|rejected|published|sent)

campaign_sends              (per workspace)
  id; workspace_id; draft_id; audience_rule; consented_count; skipped_count; sent_at
```

Attribution events store no consumer names or contacts. Order references stay inside the merchant's workspace; cross-workspace reports use counts only.

## 8. Permissions and tenant isolation

| Action | Owner | Admin | Member | Platform admin | Link issuer |
|---|---|---|---|---|---|
| Approve campaign drafts | yes | Decision needed | no | no | n/a |
| Send promotional messages | yes | Decision needed | no | no | n/a |
| Record customer consent | yes | yes | yes (at counter) | no | n/a |
| See own link analytics (aggregate) | n/a | n/a | n/a | yes, all | yes, own links |
| Resolve attribution disputes | no | no | no | yes | no |

Negative tests: a promotional send to a non-consented customer is refused and counted; a link issuer never sees a referred merchant's records; customer lists never cross workspaces.

## 9. Privacy

Consent is explicit, recorded, versioned and withdrawable in one click. No customer data leaves the merchant's workspace. Link analytics are aggregate. No inference of religion, health or other sensitive traits for targeting (AE-D05). Counsel reviews messaging, consent and referral wording.

## 10. Non-goals

Paid advertising of any kind; paid influencer endorsements; purchased lists; SMS sending in MVP; review systems; referral rewards; a second link or tracking system separate from #1182.

## 11. Acceptance tests

1. No campaign content is published or sent without an owner decision record.
2. Promotional email to a customer without consent is refused by `consent.Gate`; unsubscribe works in one click.
3. Frequency cap enforced.
4. Self-referral and staff orders are excluded; refunds deducted.
5. Referral link resolves through the #1182 link service; no other link table exists.
6. Attribution events contain no personal data.
7. Generated drafts contain no fabricated reviews, testimonials, prices or health claims (content checks plus owner review).

## 12. Metrics

Drafts approved versus rejected; consented customer share per store; promotional sends and unsubscribe rate; QR scans; referral links issued, opened, activated, genuine first orders; flagged and excluded attributions; acquisition labor and travel cost (tracked separately, per AE-D16). Baselines before targets.

## 13. Open founder decisions

1. Referral compensation and any customer incentive (founder-reserved; none proposed).
2. Frequency cap.
3. Admin rights to approve and send campaigns.
4. First external channels during the low-profile period.
5. Attribution wording and size of "Powered by AumKeeper".

## 14. Dependencies

#1182 link service (milestones #1176-#1181) for OM05; AE-D07 (stakeholder collaboration under Operation Aum Connect) for influencer and referrer capacities; PR #1222 for Aum Influencer identity; AE-D16 for genuine-order rules and reports; AE-D17 for publication and external channels; AE-D03 for QR codes and listings; AE-D05 for food claims; counsel review; architecture review before implementation.
