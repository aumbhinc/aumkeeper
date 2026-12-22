# Certified Store Publication Architecture

| Field | Value |
|---|---|
| Document ID | AE-D17 |
| Title | Certified Store Publication Architecture |
| Version | 0.1 draft |
| Revision date | 2026-12-21 |
| Responsible agent | Worker W3 (Operation Aum Ecosystem) |
| Approval status | Draft, awaiting founder approval |
| Related GitHub issues | #1255 (Operation Quiet Prosperity), #1254 (AumGrowth, AG02), #1250 (AumMarket, AM01, AM04, AM06, AM09), #1253, #1198 and #1243 (live store list and new-store check), PR #1237 (Go Online email), PR #1208 (branded store 404), #893 and PR #977 (shop subdomains), #1061 (custom domains), #1164 and PR #1174 (age restriction), #140 (tenant isolation) |
| Canonical home | `docs/ecosystem/AE-D17-store-publication.md` in aumbhinc/aumkeeper |
| Open decisions and dependencies | AumTrust certification criteria and expiry; new founder opt-in decision for any public sitemap entry or listing (PR #1243, AE-D07 D6); whether certification is required for sitemap inclusion of a store's own pages or only for AumMarket; withdrawal latency targets; which external channels are supported first; counsel review of certification wording; AE-D03, AE-D16, AE-D20 |

## 1. Status legend and purpose

**Implemented** (code on `main`, cited), **Approved** (founder approval cited), **Proposed**, **Blocked**.

This document specifies how a store moves from private to publicly discoverable, and back, safely. It is the single publication path used by AumMarket (AE-D03), AumGrowth (AE-D16), AumChef recipes (AE-D04) and organic marketing (AE-D20). It adds gates and projections on top of the existing storefront; it does not replace it.

Founder principles applied (#1255): owner approval first; certification is not regulatory approval; external channels only with merchant authorization; prompt withdrawal; zero paid marketing; merchant brand first with transparent AumKeeper attribution.

## 2. What already exists

| Stage | State | Evidence |
|---|---|---|
| Store record with merchant-approved public identity | Implemented | `Storefront`, `internal/repository/storefront.go:16` |
| Go online: create store (disabled), choose priced items, publish | Implemented | `GoOnline`, `internal/repository/storefront_go_online.go:99`; inserts with `enabled=FALSE`; refused for unclaimed prospect workspaces by a database check |
| Owner enables or disables the store | Implemented | `internal/repository/storefront_owner.go:51` (`SET enabled=$2`); owner and admin only (`api/handlers/merchant_publishing.go:22`, `docs/roles.md`) |
| Readiness checklist (name and address, pickup address, contact, hours, products, logo, banner, live) | Implemented | `LoadStorefrontReadiness`, `internal/repository/storefront_readiness.go:86` |
| Per-product publication and bulk publish of reviewed items | Implemented | `SaveOnlinePublishing`, `PublishProducts`, `internal/repository/commerce.go:76,108` |
| Studio draft, publish bound to a reviewed revision, version history, rollback | Implemented | `PublishStudioDraft`, `RollbackStorefront`, `StoreVersions`, `internal/repository/storefront_publish.go:42,89,152`; test `TestStorefrontPublishAndRollback` |
| Only enabled stores and published, active, priced items are public | Implemented | `PublicStorefront`, `storefront.go:78`; `PublicCatalogFiltered`, `commerce.go:186` |
| Public projection without costs, stock counts, notes | Implemented | `PublicProduct`, `commerce.go:129` |
| Store SEO title and description | Implemented | `StoreSEO`, `internal/domain/store_theme.go:104` |
| Site sitemap and robots | Implemented | `cmd/myapp/main.go:530-548`; no shop URLs listed |
| Staff-only live store list and automatic new-store check | Implemented | `LiveStores`, `storefront.go:99`; `GET /admin/stores/live.json`, `main.go:1242`; workflow described in `docs/deploy-smoke.md`, which never writes a store address publicly (#1198, #1243) |
| Customer-eye acceptance check of a store | Implemented | `scripts/storefront-acceptance.sh` |
| Disabled store keeps order tracking for existing guests | Implemented | `TrackingStorefront`, `storefront.go:86` |
| Shop subdomains and custom domains | Implemented, switched off | `STOREFRONT_BASE_DOMAIN` (`main.go:427`), PR #977; #1061 |
| Branded store-not-found page | Proposed | PR #1208 (open) |
| Certification records | Proposed | None on `main` |
| Store or product structured data (JSON-LD), shop sitemap, QR codes | Proposed | None on `main` |
| Age-restricted products kept off the online store | Proposed | PR #1174 (open) |

## 3. Publication levels

Each level requires all levels below it. Each is a separate, recorded owner decision.

| Level | Meaning | Gate | State |
|---|---|---|---|
| L0 Private | Store exists, not enabled | none | Implemented |
| L1 Live store | `/shop/{slug}` reachable by link | Owner enables; readiness checklist | Implemented |
| L2 Indexable store | Store pages carry structured data and appear in the shop sitemap | Owner approves search indexing; ownership verified | Blocked: any public sitemap entry or search indexing needs a new founder opt-in decision; the founder decided "no public listing of stores" (PR #1243, 20 Dec 2026; AE-D07 D6) |
| L3 Certified listing | Store and products appear in AumMarket search and directory | Owner approves AumMarket participation; AumTrust certification current | Blocked on the same founder opt-in decision and on AumTrust criteria |
| L4 External channel | Store data sent to a named external channel (for example a maps or social profile, a feed) | Owner authorizes that channel; channel policy check | Proposed |

Decision needed: whether L2 requires certification or only ownership verification. Recommendation: ownership verification only, since the store is the merchant's own site; certification gates L3.

## 4. Gates

1. **Owner approval.** Recorded per level with actor, time and consent text version, in the append-only audit (`internal/repository/audit.go`). Admin approval: decision needed (default owner only for L2-L4).
2. **Ownership verification.** A workspace claimed through `/claim/{token}` (`api/handlers/owner_claim.go`) or verified by AumTrust. Unclaimed prospect workspaces never pass L1 (already enforced by `GoOnline`).
3. **Certification (L3).** AumTrust record with state, criteria version, decided by, expiry. States: pending, certified, suspended, revoked, expired. The public badge reads, in substance, "Participating business, checked by AumKeeper on [date]"; never "approved", "licensed", "inspected" or "safe". Wording for counsel.
4. **Eligibility per product.** Published, active, priced (existing rule), not in an excluded category. Restricted categories (age, licence, geography, temperature) excluded from L2-L4 until compliance gates are approved; age restriction Blocked on PR #1174.
5. **Readiness.** The existing checklist plus: structured city and ZIP (for L3), acceptance check passed.

## 5. Catalog synchronization

1. One derived projection, `public_listings` (named `market_listings` in AE-D03; one table, not two), holding only allowlisted fields. It feeds the shop sitemap, structured data, AumMarket and external feeds.
2. Writes are event-driven from the existing repository functions: `SaveOnlinePublishing`, `PublishProducts`, product update and archive, stock crossing zero, storefront enable and identity edits, Studio publish and rollback, consent changes, certification changes. Each write runs inside the source workspace's transaction or an outbox row written in it, so a listing never outlives its source change.
3. A reconciler runs on a schedule (proposed every 5 minutes) and on demand; it recomputes eligibility per workspace and deletes rows that no longer qualify. Fail closed.
4. The projection is rebuildable from source; truncating it is a safe rollback.
5. The allowlist is enforced in one function with a snapshot test that fails if any non-allowlisted column appears.

## 6. Sitemap and structured data (L2 and above)

1. `/sitemap.xml` becomes a sitemap index: the existing static marketing sitemap plus generated shop sitemaps (stores and their products) from `public_listings`, chunked under protocol limits, with `lastmod` from `source_updated_at`.
2. Canonical URL per page: the store's custom domain if live, else its subdomain if live, else `/shop/{slug}`. Marketplace pages canonical only for marketplace views.
3. JSON-LD generated from allowlisted fields only: `LocalBusiness` (name, address as published, phone, URL), `Product` and `Offer` (name, description, price, availability as in stock or out of stock), `Recipe` for AumChef. No reviews or ratings markup (no reviews exist; fabricating them is prohibited).
4. Owner previews the structured data and sitemap entry before L2 is turned on.
5. Store preview pages keep `noindex` (existing `TestStorefrontPreviewTitleAndNoindex`, `api/handlers/store_seo_test.go:71`).
6. The staff live-store list stays staff-only. A public sitemap of stores is **Blocked**: the founder decided "no public listing of stores" (PR #1243, 20 Dec 2026), so no store enters the public sitemap until the founder makes a new opt-in decision (AE-D07 D6). Owner approval alone is not enough. Links and QR codes the owner shares to their own store stay allowed (L1).

## 7. Withdrawal

Triggers and proposed targets (measure before promising):

| Trigger | Effect | Target |
|---|---|---|
| Product unpublished, archived or made ineligible | Removed from listings, structured data, sitemap, feeds | 60 seconds |
| Store disabled (L1 off) | All levels off; pages return 404 (branded page if PR #1208 merges); existing guests keep order tracking via `TrackingStorefront` | 60 seconds |
| Owner withdraws L2, L3 or L4 consent | That level and above off | 60 seconds |
| Certification suspended, revoked or expired | L3 and L4 off; L1 and L2 unaffected | 60 seconds |
| Emergency unpublish by platform admin | Chosen scope off, reason recorded, owner notified | Immediate |
| AumGrowth enrollment ends | No effect by itself; the owner's levels stay as approved | n/a |

Removed URLs answer 410 Gone (product) or 404 (store) so search engines drop them; the next sitemap generation omits them. External channels receive a removal or are disconnected; where a channel cannot be updated automatically, the owner is told what to remove manually.

## 8. External channels (L4)

1. Per channel, per merchant authorization: channel name, data sent, how to revoke. Stored with consent text version.
2. AumKeeper never posts in the merchant's name without a specific approval of that post (AE-D20).
3. No paid channel, boosted post or ad product (#1255).
4. Channel terms and data-sharing review by counsel before each channel is offered.
5. Credentials for external channels follow the platform's secret handling; tokens are scoped to the merchant and revocable.

## 9. Permissions and tenant isolation

| Action | Owner | Admin | Member | Store PIN | Platform admin |
|---|---|---|---|---|---|
| L1 enable or disable | yes | yes (existing) | no | no | no |
| Approve or withdraw L2, L3, L4 | yes | Decision needed | no | no | no |
| Certify, suspend, revoke | no | no | no | no | yes (AumTrust process) |
| Emergency unpublish | no | no | no | no | yes |

Negative tests added to `docs/tenant-isolation-audit.md`: a projection row never exists for an ineligible source; one workspace cannot affect another's listings; staff cannot raise a store's level (only owners approve levels; staff can only lower them by emergency action); no private field in sitemap, JSON-LD or feed.

## 10. Acceptance tests

1. Each level is unreachable until the level below and its gate pass.
2. Each withdrawal trigger removes the item from sitemap, JSON-LD, AumMarket and feeds within target.
3. Reconciler deletes a row whose source was changed directly in the database.
4. Snapshot test of allowlist.
5. Preview pages remain `noindex`.
6. Canonical URL follows custom domain, subdomain, then path.
7. Existing guest order tracking still works after disabling.
8. Unclaimed prospect workspace cannot go above L0.

## 11. Open founder decisions

1. Certification requirement for L2.
2. Admin approval rights for L2-L4.
3. Withdrawal targets.
4. First external channels, if any, during the low-profile period.
5. Badge and attribution wording (counsel).
6. Owner opt-in to public listing, sitemap and search indexing (PR #1243 recorded no public listing; AE-D07 D6). L2 and L3 stay Blocked until decided.

## 12. Dependencies

AumTrust (certification and ownership verification); AE-D03 (AumMarket consumer of the projection); AE-D16 (growth program uses L1-L3); AE-D20 (campaigns and QR codes link to canonical URLs); AE-D04 (recipe pages); PRs #1174, #1208, #977; architecture review before implementation.
