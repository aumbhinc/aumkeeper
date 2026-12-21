# AumMarket Product Requirements

| Field | Value |
|---|---|
| Document ID | AE-D03 |
| Title | AumMarket Product Requirements |
| Version | 0.1 draft |
| Revision date | 2026-12-21 |
| Responsible agent | Worker W3 (Operation Aum Ecosystem) |
| Approval status | Draft, awaiting founder approval |
| Related GitHub issues | #1250 (epic), #1253 (Operation Aum Ecosystem), #1255 (Operation Quiet Prosperity), #1254 (AumGrowth), #1251 (AumChef), #1252 (AumFood), #1182 (Operation Aum Connect), #1164 and PR #1174 (age-restricted products), #1158 and PR #1161 (made-to-order items), PR #1221 (quote request alerts), #1196, PR #1200 and PR #1222 (Aum Influencer), #893 and PR #977 (shop subdomains), #1061 (custom domains), #140 (tenant isolation) |
| Canonical home | `docs/ecosystem/AE-D03-aummarket.md` in aumbhinc/aumkeeper |
| Open decisions and dependencies | Certification criteria and revocation (AumTrust); public field allowlist; plan-tier requirement; marketplace path; ranking policy; restricted-category gates; AE-D07 (stakeholder collaboration under Operation Aum Connect, #1182); AE-D17 (store publication mechanics); architecture review before any implementation |

## 1. Status legend

Every feature carries exactly one state:

- **Implemented**: code is on `main`; the file or merged PR is cited.
- **Approved**: the founder approved it; the approval is cited.
- **Proposed**: described here or in an open issue or PR; not approved for build.
- **Blocked**: cannot proceed until a named dependency is resolved.

An open issue or open PR is not a delivered feature. #1250 approves the intent to create AumMarket, but every slice there is written as "Proposed implementation (subject to founder approval of commercial and certification policy)". Every AumMarket slice below is therefore Proposed or Blocked. Rows marked Implemented describe existing single-store features that AumMarket builds on.

## 2. Problem and users

Independent businesses on AumKeeper can publish a storefront at `/shop/{slug}`, but each store is an island: a consumer must already know the address. There is no cross-store discovery, no public directory, and shops are not in the sitemap. The only list of live stores is staff-only (`LiveStores`, `internal/repository/storefront.go:99`, serving `/admin/stores/live.json`; its comment says the stores are not listed publicly).

AumMarket is the proposed public discovery layer across participating certified shops. AumKeeper stays the system of record: a listing is a projection of what the owner already published in their own store, never a copy the platform edits.

Operation Quiet Prosperity (#1255) sets the growth posture: zero paid marketing, low profile until the founder decides otherwise, and "market the stakeholders, prove their prosperity". AumMarket promotes merchants under their own brand. AumKeeper is identified as the technology provider (for example a small "Store powered by AumKeeper" line next to the certification badge) without dominating the merchant's brand.

| User | Need | Capacity |
|---|---|---|
| Consumer | Find products, menu items, services and businesses nearby or nationwide; reach the shop to buy or ask for a quote | Anonymous; no account needed to browse |
| Business owner | Be found without extra data entry; control what is shown; see whether it brings orders | Workspace Owner (`domain.RoleOwner`, `internal/domain/account.go:35`) |
| Business admin | Manage participation for the owner | Workspace Admin (`account.go:36`) |
| Platform staff | Certify, moderate, handle reports, emergency unpublish | Platform admin (`ADMIN_EMAILS`, `docs/roles.md`) |
| Culinary creator | Recipes discoverable next to ingredients and prepared food | AE-D04; depends on AE-D07 |
| Aum Influencer | Introduce businesses and consumers | Proposed (#1196; PRs #1200 and #1222 open, not merged) |

"Nationwide" means participating eligible shops across the United States. AumMarket does not claim to index every US business (#1250).

## 3. What already exists

AumMarket must reuse these. It must not build a second catalog, checkout, quote system, database or permission system (#1255).

| Capability | State | Evidence | Relevance |
|---|---|---|---|
| Public storefront `/shop/{slug}` | Implemented | Route `cmd/myapp/main.go:585`; `NewPublicStorefrontHandler`, `api/handlers/storefront.go:98`; production check on a development store recorded in `docs/capability-register.md` section 7 | Every result links here. Sends `Cache-Control: no-store` and a frame-ancestors CSP, allows only GET and HEAD (`storefront.go:103`) |
| Only enabled stores resolve | Implemented | `PublicStorefront` filters `s.enabled` (`internal/repository/storefront.go:78`) | First eligibility condition |
| Storefront holds merchant-approved public identity only | Implemented | `Storefront` struct comment, `storefront.go:16` | Base of the field allowlist |
| Go online (creates the store, publishes priced items) | Implemented | `GoOnline`, `internal/repository/storefront_go_online.go:99`; refused for unclaimed prospect workspaces | Activation entry point (AE-D16, AE-D17) |
| Product page `/shop/{slug}/p/{id}` | Implemented | `main.go:587`; `api/handlers/storefront_product.go:32`; `PublicProductByID`, `storefront_go_online.go:168` | Detail target |
| Public product projection without costs, stock counts or notes | Implemented | `PublicProduct`, `internal/repository/commerce.go:129`; stock only as `InStock` | Listing record is a subset |
| Per-product publishing, price, fulfilment flags | Implemented | `OnlinePublishing`, `commerce.go:38`; `SaveOnlinePublishing`, `commerce.go:76`; `api/handlers/merchant_publishing.go:17`, owner and admin only (`docs/roles.md`) | AumMarket adds a separate opt-in on top |
| In-store search and categories | Implemented | `PublicCatalogFiltered`, `commerce.go:186`: each word (max 8, 64 characters) must match name, description or category by `ILIKE`; 100 per page, keyset by ID; `PublicCategories`, `commerce.go:217` | Proven matching and escaping (`likeEscaper`, `commerce.go:164`). Per-store, unranked, unindexed: no full-text or trigram index exists in the repository |
| Quote requests | Implemented | `/shop/{slug}/ask` (`main.go:604-606`); `api/handlers/service_inquiry.go` (`InquiryCaps` 30 per store per hour, 5 per contact); `internal/repository/service_inquiry.go`; migration `202612201833_service_inquiries` | AM05 handoff; owner email alerts in PR #1221 (open) |
| Guest pickup checkout, signed quote bound to one store | Implemented | `main.go:593-599`; `api/handlers/checkout_quote.go`; registered only with `STOREFRONT_ORDERS_ENABLED` and a signing key; `TestGuestCheckoutReleaseGates` (`docs/tenant-isolation-audit.md`) | AM05 handoff; no cross-store cart |
| Order channel (counter or online) | Implemented | Migration `202612112200_order_channel` | Attribution extends it |
| Store Studio publish, versions, rollback | Implemented | `internal/repository/storefront_publish.go:42,89` | Owner-reviewed publication pattern |
| Store SEO title and description | Implemented | `StoreSEO`, `internal/domain/store_theme.go:104` (60 and 160 runes) | Listing title and description |
| Promotion banner | Implemented | `api/handlers/store_promo.go` (#929) | Owner-controlled marketing text |
| Product attributes | Implemented | `ProductMaster.Attributes`, `internal/domain/product_master.go:10` | Possible facets; not structured enough for AumFood (AE-D05) |
| Business state and time zone | Implemented | `Workspace.State`, `Workspace.TimeZone`, `internal/domain/account.go:16-22` | Only structured location; pickup address is free text; no city, ZIP or coordinates |
| Sitemap and robots | Implemented | `main.go:530-548`; static marketing and industry pages; no shops | AM06 extends it (mechanics in AE-D17) |
| Shop subdomains and custom domains | Implemented, switched off | `STOREFRONT_BASE_DOMAIN` (`main.go:427`), activation PR #977; custom domains flag (#1061) | Canonical URL rules |
| Public website helper | Implemented | `api/handlers/public_assistant.go`: no sign-in, no business data, stores no questions | AM07 boundary |
| Owner decision engine | Implemented | `api/handlers/owner_decision.go`; owner-only | Approval of Aum-suggested listing text |
| Append-only audit | Implemented | `internal/repository/audit.go` | AM09 audit trail |
| QR codes | Proposed | No QR code in the repository | AM06 |
| Personalized links with transparent analytics | Proposed | Planned in Operation Aum Connect #1182 (milestones #1176-#1181); `/connect` page in PR #1183 (open) | Campaign markers in AM06 and AM08 reuse this link system (AE-D20) |
| Age-restricted products off the online store | Proposed | #1164, PR #1174 open | Blocks restricted categories |
| Made-to-order menu items | Proposed | #1158, PR #1161 open | Blocks restaurant menus |
| Aum Influencer registration | Proposed | PR #1222 open | Attribution must not assume it |

## 4. Requirements

Slice IDs match #1250. All Proposed unless stated.

### AM01. Audit, certification criteria, opt-in and field allowlist (Proposed; certification Blocked on AumTrust)

1. Architecture audit of section 3; split into nonduplicative child issues.
2. A listing requires all of: store enabled; owner approval of AumMarket participation recorded separately (going online is not consent to be listed); business certified under AumTrust; product published, active and priced under the existing rule in `PublicCatalogFiltered`.
3. Certification states: none, pending, certified, suspended, revoked, expired. Only certified, unexpired businesses are listed.
4. Certification means "met AumKeeper's participation checks on a date". It is never presented as regulatory approval, a licence, an inspection or an endorsement. Wording for counsel.
5. Public field allowlist, enforced in one repository function with a test that fails when a projection column is added:
   - Business: display name, description, logo, banner, public phone, contact email if published, pickup address as published, state, city and ZIP once structured, hours once modelled, certification state and date, canonical store URL.
   - Product: the `PublicProduct` fields.
   - Never: cost, stock count, wholesale price, tiers, supplier, customers, orders, staff, notes, workspace ID in a URL.
6. Decision: whether participation needs a plan tier. Proposal, needs founder approval. Existing pricing is unchanged.

### AM02. Public marketplace and business directory (Proposed)

1. **Public exposure Blocked** on a new founder opt-in decision: the founder decided on 20 Dec 2026 that stores are not listed publicly (PR #1243; AE-D07 D6). Until then nothing below is reachable by the public. Proposed path `/market`; must not collide with shop host routing (`newStorefrontHosts`, `main.go:427`).
2. Directory by category, state, city, ZIP. Needs owner-confirmed structured address fields. Any geocoding provider is a cost decision (Proposal, needs founder approval).
3. "Near me" only after browser permission, per request, never stored or logged. Otherwise state or ZIP typed by the consumer.
4. Server-rendered, works without JavaScript, mobile-first, accessible (`docs/design-directive.md`).

### AM03. Unified product, menu and service search (Proposed)

1. One search across products, menu items, services and (later) recipes. Filters: price, in stock, fulfilment (pickup, delivery, shipping, quote), category, distance.
2. PostgreSQL full-text plus `pg_trgm` on the listing table (AM04), never on tenant tables.
3. Reuse `searchPatterns` limits (`commerce.go:168`).
4. Keyset pages (proposed 24) and a hard result cap.
5. Restaurant menus **Blocked** on #1158 / PR #1161.

### AM04. Listing synchronization and prompt withdrawal (Proposed)

1. `market_listings` is a derived projection, rebuilt from source records. Mechanics in AE-D17.
2. Withdrawal triggers: product unpublished or archived, store disabled, owner withdraws participation, certification suspended, revoked or expired, emergency unpublish. Proposed target: gone from search, pages and sitemap within 60 seconds; other changes within 5 minutes. Measure before promising.
3. A reconciler hides any listing whose source no longer qualifies. Fail closed: unconfirmed eligibility hides.
4. Withdrawn listing pages return 410 Gone (or 404) and leave the sitemap at the next regeneration.
5. Stock exposed only as `InStock`.

### AM05. Detail pages and handoff to the merchant (Proposed)

1. Primary action goes to the existing store page, cart, guest checkout or `/shop/{slug}/ask`.
2. No cross-store cart, new payment processor or platform-held funds (#1250).
3. Fulfilment terms are the merchant's own; no platform delivery promises.

### AM06. Owner-approved marketing, organic search and QR codes (Proposed)

1. Zero paid marketing (#1255): no paid search, paid social, paid endorsements, sponsorships, purchased traffic or paid lead generation. No paid placement in results.
2. Canonical URLs: the merchant's store (or its live custom domain or subdomain) is canonical for its own products; marketplace pages are canonical only for marketplace views (category, city).
3. Structured data (schema.org `LocalBusiness`, `Product`, `Offer`) from allowlisted fields only, owner-previewed before first publication.
4. Sitemap index of certified, approved listings only (mechanics in AE-D17). **Blocked** on the new founder opt-in decision for public listing (PR #1243; AE-D07 D6).
5. QR codes and share links per store and product, generated server-side, encoding the canonical URL plus a first-party campaign marker from the link system planned in #1182 (see AE-D20); printable for counter, window and flyer use. The owner downloads them; AumKeeper posts nothing externally.
6. External channels (social profiles, maps listings, email lists) only with the merchant's explicit authorization per channel and within that channel's policies.
7. No unsolicited messages. Merchant brand first; AumKeeper attribution small and transparent. The existing Google Ads tag (`internal/adtag`) is not added to merchant or marketplace pages.

### AM07. Aum-assisted discovery (Proposed)

1. Natural language becomes AM03 structured filters, answered only from current eligible listings. No invented price, availability, claim or certification.
2. Each answer links its listings; "no match" is said plainly.
3. Same boundary as `public_assistant.go`: no private data, no stored questions, rate limits, cost cap.
4. Ranking by relevance, availability and distance. No hidden or paid preference.
5. AumFood filters (AE-D05) feed structured filters only; Aum never infers religion or health from a query.

### AM08. Owner analytics (Proposed)

1. Per business, visible to owner and admins: impressions, clicks, QR scans, quote requests, orders and attributed sales from AumMarket. Reported as attributed, not proven incremental (AE-D16).
2. First-party marker from click or QR scan to the same store's checkout or quote; stored as a source value next to the existing order channel. No cross-site tracking.
3. Platform aggregates with small counts suppressed (proposed: under 5 shown as "fewer than 5").

### AM09. Certification administration, moderation, restricted products (Proposed; restricted categories Blocked)

1. `/admin/market` for platform admins (404 otherwise): queue, suspend, revoke, emergency unpublish, each with reason and audit record.
2. Public, rate-limited "report this listing"; reporter contact optional, staff-only.
3. Restricted categories excluded until compliance gates are approved; age restriction **Blocked** on #1164 / PR #1174. Category rules for counsel.
4. Owner notified of suspension or revocation with reason and appeal path (wording for counsel).

### AM10. Staging pilot (Proposed)

1. Staging with synthetic stores; real merchants, even on staging, and any public exposure are **Blocked** on the new founder opt-in decision for public listing (PR #1243; AE-D07 D6). No production enablement or real certification without founder approval.
2. Flag `MARKET_ENABLED` (proposed) off by default; rollback is flag off plus truncating the projection.
3. Verify search, isolation, withdrawal latency, checkout and quote handoff, accessibility, performance, and no regression to the five-minute first-sale golden path.

## 5. Data model sketch (Proposed)

```
market_participation
  workspace_id PK; approved bool default false; approved_at; approved_by
  structured_city, structured_zip, lat, lng (nullable, owner-confirmed)

store_certifications        (owned by AumTrust; see AE-D17)
  workspace_id; state; criteria_version; decided_by; decided_at; reason; expires_at

market_listings             (derived, rebuildable)
  id; kind (business|product|service|menu_item|recipe)
  workspace_id; source_id; store_slug
  title; summary; category; price_cents; in_stock
  pickup; delivery; shipping; inquiry
  state; city; zip; geo
  search_vector tsvector; trigram index on title
  source_updated_at; synced_at
  UNIQUE (kind, workspace_id, source_id)

market_reports
  id; listing_id; reason_code; note; reporter_contact (nullable); status; handled_by

market_daily_counts
  day; listing_id; impressions; clicks; qr_scans; quote_requests; orders
```

Recipes join from AE-D04; dietary attributes from AE-D05's ontology by reference, never copied as free text.

## 6. Permissions and tenant isolation

| Action | Owner | Admin | Member | Store PIN | Platform admin | Anonymous |
|---|---|---|---|---|---|---|
| Approve or withdraw participation | yes | Decision needed | no | no | no | no |
| Edit structured address | yes | yes | no | no | no | no |
| Download QR codes and share links | yes | yes | no | no | no | no |
| View own analytics | yes | yes | no | no | no | no |
| Certify, suspend, revoke, emergency unpublish | no | no | no | no | yes | no |
| Browse, search, report | yes | yes | yes | yes | yes | yes |

1. Marketplace handlers read only `market_listings`; never `products`, `orders`, `customers` or other tenant tables.
2. Each listing write is keyed by its source workspace and checked against that workspace's eligibility in the same transaction.
3. URLs carry store slug and listing ID, never a workspace ID (`storefront.go:76-77`).
4. Negative tests added to `docs/tenant-isolation-audit.md`: unpublished, disabled, unapproved, uncertified, expired or revoked sources never appear; no private field in HTML, JSON-LD or sitemap; a listing cannot hand off to another store's checkout; a member cannot approve participation.

## 7. Privacy

1. No account to browse; no consumer profile.
2. Location per request with permission; not stored.
3. Queries kept only as aggregate normalized term counts with small counts dropped; never tied to an identifier.
4. QR markers identify a campaign, never a person.
5. Order and quote contact data stay in the merchant's workspace.
6. Privacy notice and terms changes go to counsel (`docs/legal-review-draft.md` placeholders are unresolved).

## 8. Non-goals (MVP)

Cross-store cart; new payment processor; listing fees or commissions (none decided); paid placement or any paid marketing; consumer accounts; reviews and ratings; delivery logistics; indexing non-participating businesses; restricted categories; any claim that certification equals legal compliance.

## 9. Acceptance tests

1. A product is searchable only with store enabled, participation approved, certification current and product published, active and priced; removing any condition hides it.
2. Each withdrawal trigger in AM04 removes the listing from search, page and sitemap within the measured target.
3. Snapshot of HTML, JSON-LD and sitemap contains no private field.
4. Two synthetic tenants: A cannot alter B's listings; guessed IDs return 404.
5. Long, wildcard and 8+ word queries behave as `searchPatterns`.
6. Aum answers cite only listings from the structured query; an empty result says so.
7. "Near me" without permission falls back; no location in logs.
8. Handoff reaches the right store; the signed checkout quote still refuses another store.
9. QR code resolves to the canonical URL; marker counted once per scan; no personal data in the code.
10. Keyboard and screen-reader pass on directory, search and detail.
11. First-sale golden path timing unchanged with the flag on and off.

## 10. Metrics

Baselines first, then targets (#1250): opt-in to searchable time; withdrawal latency; search-to-shop click rate; search-to-order and search-to-quote conversion; QR scans to orders; attributed merchant revenue (labelled attributed, not incremental); active certified shops; private-data leakage incidents (must be zero).

## 11. Open founder decisions

1. **Public listing opt-in (blocking):** the founder decided "no public listing of stores" (PR #1243, 20 Dec 2026). Any public AumMarket page, directory or search needs a new founder decision (AE-D07 D6).
2. Certification criteria, cadence, expiry, appeal (with AumTrust).
3. Plan-tier requirement; any future fee or commission (none implied).
4. `/market` versus subdomain; public module name.
5. Whether admins may approve participation.
6. Ranking policy; confirm no sponsored placement during Quiet Prosperity.
7. Geocoding provider and cost, or ZIP-only distance.
8. Restricted categories and gates (counsel).
9. Wording and size of the "powered by AumKeeper" attribution during the low-profile period.

Naming (decided by the founder, relayed by Big Cat I): there is no separate AumConnect programme. Stakeholder collaboration is part of Operation Aum Connect (#1182) and is specified in AE-D07.

## 12. Dependencies

- **AE-D07 (stakeholder collaboration under Operation Aum Connect, #1182)**: one identity, many capacities; needed before chefs, Aum Influencers or other non-member capacities touch listings. MVP uses existing roles only.
- **AumTrust certification**: owns certification records, criteria, expiry, revocation, appeal. AM01 certification and AM09 are Blocked until criteria are approved.
- **AE-D17 Certified Store Publication Architecture**: publication, sync, sitemap, structured data and withdrawal mechanics.
- **AE-D16 AumGrowth** and **AE-D20 Organic Marketing and Referrals**: attribution, campaign and link rules.
- **AE-D04 AumChef**, **AE-D05 AumFood**: recipe listings and dietary filters.
- Open PRs: #1174 (age restriction), #1161 (made-to-order), #1221 (quote alerts, desirable).
- Architecture review before implementation (#1253).
