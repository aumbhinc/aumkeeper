# AumChef Product Requirements

| Field | Value |
|---|---|
| Document ID | AE-D04 |
| Title | AumChef Product Requirements |
| Version | 0.1 draft |
| Revision date | 2026-12-21 |
| Responsible agent | Worker W3 (Operation Aum Ecosystem) |
| Approval status | Draft, awaiting founder approval |
| Related GitHub issues | #1251 (epic), #1250 (AumMarket), #1252 (AumFood), #1253 (Operation Aum Ecosystem), #1255 (Operation Quiet Prosperity), #1254 (AumGrowth), #1182 (Operation Aum Connect), #1196, PR #1200 and PR #1222 (Aum Influencer), #1126 and PR #1143 (proposed platform roles matrix), #1158 and PR #1161 (made-to-order items) |
| Canonical home | `docs/ecosystem/AE-D04-aumchef.md` in aumbhinc/aumkeeper (proposed path; Big Cat I assembles the PR) |
| Open decisions and dependencies | Whether a chef is an Aum Influencer classification or its own capacity; recipe ownership and licence terms (counsel); any royalty or commission (founder-reserved); food-sale eligibility rules (counsel); AE-D07 collaboration architecture under Operation Aum Connect (#1182); AumTrust certification; AE-D05 food ontology; AE-D03 listings |

## 1. Status legend

**Implemented** (code on `main`, cited), **Approved** (founder approval cited), **Proposed**, **Blocked** (named dependency). An open issue or PR is not a delivered feature. #1251 approves adding culinary creators as stakeholders and calls every workstream "proposed"; AumChef is a proposed module name. No recipe, ingredient, meal-kit or chef code exists on `main` (search of `internal/` and `api/` for recipe, bundle and kit returns nothing). Every AumChef slice is Proposed or Blocked.

## 2. Problem and users

Culinary creators (home cooks with a following, professional chefs, caterers, educators) produce recipes that move groceries and prepared food, but the sale happens elsewhere and the store that sells the ingredients sees no connection. Independent grocers and kitchens on AumKeeper have the products but no recipe content. AumChef connects them: a chef publishes a recipe, links ingredients to products that participating stores already sell, and can agree with a store to offer a meal kit or prepared dish. Each store remains the seller of record; each party keeps ownership of its own data and content ("Aum recommends. Humans approve. Stakeholders retain ownership.").

Under Operation Quiet Prosperity (#1255), recipes and merchant collaborations are organic content: no paid promotion, no paid endorsements, merchant and chef brands first.

| User | Need | Capacity |
|---|---|---|
| Chef or culinary creator | Publish and own recipes; be credited; collaborate with stores | Signed-in person, possibly without a business; capacity defined by AE-D07 |
| Store owner (grocery, restaurant, kitchen) | Approve which chefs may link to or collaborate with the store; decide prices; fulfil | Workspace Owner |
| Store admin | Manage collaborations for the owner (decision needed) | Workspace Admin |
| Consumer | Find a recipe, buy its ingredients, a kit or the prepared dish from one store | Anonymous guest at the existing checkout |
| Platform staff | Moderate recipes, handle IP and safety reports | Platform admin |

## 3. What already exists

| Capability | State | Evidence | Use in AumChef |
|---|---|---|---|
| Product catalog with name, brand, category, unit, price, cost, packs, barcodes | Implemented | `domain.Product`, `internal/domain/product.go:48`; `Unit` at `product.go:59`; repository `internal/repository/product_catalog_repo.go` | Ingredients link to these products; never copied |
| Free-form product attributes | Implemented | `ProductMaster.Attributes`, `internal/domain/product_master.go:10` | Not used for allergens (AE-D05 needs structured, owner-confirmed data) |
| Product photos, including photo drafting by members | Implemented | `api/handlers/product_photo.go` (`canDraftPhoto`, owners, admins, members only) | Pattern for recipe photos |
| Public storefront, product page, cart, guest pickup checkout, quote requests | Implemented | `cmd/myapp/main.go:585-606`; `internal/repository/commerce.go`; `api/handlers/service_inquiry.go` | Recipe purchase hands off here; catering via quote requests |
| Per-product publishing with fulfilment flags | Implemented | `OnlinePublishing`, `commerce.go:38` | Kits and prepared dishes are store products published the usual way |
| Profit snapshot that refuses a figure when cost is missing | Implemented | `ProfitSnapshot.GrossProfit`, `internal/repository/profit.go:19-20` | Model for AC05 costing: unknown cost means no margin shown |
| Owner decision engine (approve or reject recommendations) | Implemented | `api/handlers/owner_decision.go`; owner-only (`docs/roles.md`) | Approval surface for collaboration requests and Aum suggestions |
| Scoped, expiring, revocable access by a non-member | Implemented | Specialist Aum grants: `internal/aum/grants.go:21-46` (owner-only, at most 30 days, named tools); support access: `api/handlers/support_access.go:16-23` | Pattern for chef collaboration grants: consent written out, scoped, expiring, revocable, audited |
| Signed-in access without a business | Proposed | `RequireSignedIn` in PR #1222 (open) | Chefs without a store need it |
| Aum Influencer registration with "creator" classification and staff-verified credentials | Proposed | PR #1222 (open); terminology PR #1200 (open); founder approval of the Aum Influencer identity on #1196 (2026-12-20) | Candidate home for chef identity (AC01) |
| Platform roles matrix | Proposed | #1126, PR #1143 (open) | Must be reconciled before a new capacity is added |
| Made-to-order items (no stock tracking) | Proposed | #1158, PR #1161 (open) | Prepared dishes depend on it |
| Append-only audit | Implemented | `internal/repository/audit.go` | Recipe versions, collaborations, withdrawals |

## 4. Requirements

Slice IDs match #1251. All Proposed unless stated.

### AC01. Chef identity and scoped capabilities (Proposed; Blocked on AE-D07 and founder decision)

1. One identity, many capacities: a chef is a signed-in user record with a chef capacity, not a new account type. The same person may also own a business.
2. Reuse, do not duplicate. Preferred option: "chef" (or "culinary creator") as a classification under Aum Influencer (#1196 lists "creator"), using the registration and credential model in PR #1222. Decision needed.
3. Chef capacities grant nothing inside a business by themselves. Access to a store comes only from an owner-approved collaboration (AC04).
4. Optional, staff-verified credentials (culinary school, food handler card, licence) shown as "Unverified (self-declared)" until checked, as in PR #1222. No licence numbers or government IDs collected.

### AC02. Recipe editor (Proposed)

1. Fields: title, summary, servings (portions), yield, prep and cook time, equipment, ordered steps, notes, photos, cuisine and category tags.
2. Ingredient lines: quantity, unit, ingredient (from the AE-D05 ontology where possible, else free text marked "unclassified"), preparation note, optional flag, substitution options.
3. Allergen and dietary data are derived from ingredients through AE-D05 and shown with their confidence state; the chef confirms. Unknown remains unknown.
4. Versioning: every published change creates an immutable version. Collaborations and store links reference a version.
5. Ownership: the chef owns the recipe. Publication and withdrawal are the chef's actions. Withdrawal removes the public page and AumMarket listing promptly (AE-D17 targets) and notifies linked stores; existing orders are unaffected.
6. Drafts are private to the chef.

### AC03. Public recipe pages, AumMarket search and store links (Proposed)

1. Public recipe page with canonical URL, schema.org `Recipe` structured data, and chef attribution.
2. "Buy the ingredients" per participating store: ingredient lines matched to that store's published products, chosen and approved by the store owner (Aum may suggest matches; the owner approves). Handoff to the existing cart and guest checkout of that one store. No cross-store cart.
3. Meal kits and prepared dishes are ordinary products in the store's catalog, published by the store, linked to the recipe version.
4. Recipes appear in AumMarket as `kind = recipe` (AE-D03) only when published and the chef has approved discovery.
5. Missing or out-of-stock ingredients are shown as such; prices are the store's current online prices.

### AC04. Chef and store collaboration (Proposed; Blocked on AE-D07)

1. Either side may propose; the store owner must approve. The approval records: the recipe version, permitted use (link ingredients, sell kit, prepare dish), attribution text, which party fulfils, start and end dates, cancellation notice.
2. Agreement wording and licence terms are flagged for counsel. No money terms are recorded in MVP (AC06).
3. A collaboration gives the chef read access only to what the store has published publicly plus aggregate results of the collaboration (AC05, metrics). Never cost, stock counts, customers, orders or staff.
4. Revocation by either party ends new sales of collaboration products at once; the store unpublishes or relabels them; audit records who revoked and why.
5. Modelled on the grant pattern in `internal/aum/grants.go`: explicit consent, scope, expiry, revocation, audit.

### AC05. Costing, yield, margin and estimated nutrition (Proposed)

1. Inside the store's workspace only: the owner sees recipe cost from the store's own product costs and yield, and margin at a chosen price. If any ingredient cost is unknown, no margin figure is shown (same rule as `ProfitSnapshot.GrossProfit`).
2. Aum may recommend a price; the owner approves through the owner decision engine. No automatic price change.
3. Estimated nutrition is computed from AE-D05 reference data, labelled "Estimate" with its source; never a verified or regulatory nutrition label unless separately reviewed. No health claims.
4. The chef never sees the store's costs or margins.

### AC06. Royalties, commissions and attribution ledger (Proposed design only; implementation Blocked)

1. Design an attribution ledger that records which recipe and collaboration an order came from (counts and order totals, no customer data).
2. No royalties, commissions, payouts or money movement, and no new fees, until the founder approves financial terms and compliance (#1251; #1255 reserves referral and partner compensation). Any figures are "Proposal, needs founder approval".

### AC07. Food safety, allergens, licensing and IP (Proposed; selling Blocked on eligibility rules)

1. Only eligible merchants sell food. Eligibility criteria (commercial kitchen, cottage food rules, local permits) come from AumTrust and counsel; AumKeeper certification never replaces a legal permit, and pages say so.
2. Allergen disclosure on every kit and prepared dish comes from owner-confirmed data (AE-D05). A chef-declared allergen is a declaration, not a store confirmation.
3. Temperature-sensitive items: pickup only in MVP unless the store confirms its own delivery handling; no shipping of perishables.
4. Moderation and reporting: unsafe instructions, IP infringement (copied recipes or photos), misleading claims. Staff can unpublish with reason and audit; the chef can appeal.
5. No medical or health claims in recipe text; flagged words prompt review.

### AC08. Pilot (Proposed)

Staging only, with consenting eligible merchants and chefs or synthetic accounts: recipe-to-grocery and recipe-to-prepared-food journeys; tests for tenant isolation, accessibility, audit, withdrawal and rollback. No production launch, paid contracts, payouts or new fees without founder approval.

## 5. Data model sketch (Proposed)

```
recipes
  id; owner_user_id; status (draft|published|withdrawn); current_version_id
  discoverable bool; created_at; withdrawn_at

recipe_versions            (immutable)
  id; recipe_id; version_no; title; summary; servings; yield_text
  prep_minutes; cook_minutes; steps jsonb; tags text[]; published_at

recipe_ingredients
  id; recipe_version_id; position; quantity numeric; unit
  food_id (FK AE-D05 ontology, nullable); free_text; prep_note; optional bool

recipe_store_links         (owned by the store's workspace)
  id; workspace_id; recipe_version_id; ingredient_id; product_id
  approved_by; approved_at

chef_store_collaborations
  id; workspace_id; chef_user_id; recipe_version_id
  scope (link|kit|prepared); fulfilment_party; attribution_text
  starts_at; ends_at; status; approved_by; revoked_by; revoke_reason

recipe_attribution_counts  (aggregate only)
  day; collaboration_id; orders; order_total_cents
```

Store-owned rows carry `workspace_id` and are read only inside that workspace. Chef-owned rows carry the chef's user ID. The only crossing point is `chef_store_collaborations`, approved by the owner.

## 6. Permissions and tenant isolation

| Action | Chef (own recipe) | Store owner | Store admin | Member | Platform admin | Anonymous |
|---|---|---|---|---|---|---|
| Create, edit, publish, withdraw recipe | yes | n/a | n/a | n/a | unpublish for moderation | no |
| Link recipe ingredients to store products | no | yes | Decision needed | no | no | no |
| Approve or revoke collaboration | revoke only | yes | Decision needed | no | no | no |
| See store cost and margin for a recipe | no | yes | yes | no | no | no |
| See collaboration aggregates | yes | yes | yes | no | no | no |
| View published recipe | yes | yes | yes | yes | yes | yes |

Rules: no chef query reads a store's tenant tables; collaboration aggregates are computed inside the store's workspace and exposed as counts; negative tests for a chef guessing product, order or workspace IDs; store PIN sessions get 404 on all AumChef routes.

## 7. Privacy

Chefs see no consumer data. Consumers need no account. Attribution stores counts and totals, not people. A chef profile shows only what the chef publishes. Dietary preferences follow AE-D05 (voluntary, never inferred).

## 8. Non-goals (MVP)

Payments to chefs; cross-store carts; shipping perishables; chef-run storefronts separate from AumKeeper stores (a chef who sells is a business on AumKeeper); verified nutrition labels; paid promotion of recipes; reviews and ratings.

## 9. Acceptance tests

1. A chef without a business can draft and publish a recipe; another chef cannot read the draft.
2. Publishing creates a version; editing creates a new version; links stay on the old version until the owner re-approves.
3. A store link appears only after owner approval; revoking hides it immediately.
4. Recipe page "buy ingredients" goes to one store's existing cart with the owner-approved products at current prices.
5. Store cost and margin never appear in any chef-visible page or response.
6. Unknown ingredient cost yields no margin figure.
7. Allergen display shows confidence state; no "allergen-free" claim without owner confirmation.
8. Withdrawal removes the public page, AumMarket listing and sitemap entry within the AE-D17 target.
9. Tenant isolation matrix rows added to `docs/tenant-isolation-audit.md`.

## 10. Metrics

Recipe page views; recipe-to-store clicks; ingredient conversion (orders containing linked products after a recipe click); kit and prepared-dish orders; attributed merchant revenue (attributed, not incremental); attributed creator contribution; collaborations approved and revoked; moderation reports. Baselines before targets.

## 11. Open founder decisions

1. Chef as an Aum Influencer classification or a separate capacity under AE-D07.
2. Whether store admins may approve collaborations.
3. Recipe licence terms and default attribution (counsel).
4. Any royalty, commission or revenue share (founder-reserved; none implied).
5. Food-sale eligibility rules and which merchant types qualify (counsel, AumTrust).
6. Whether recipes without a linked store can be public.

## 12. Dependencies

AE-D07 (stakeholder collaboration under Operation Aum Connect, #1182) for capacities and cross-tenant collaboration; AumTrust for merchant food eligibility and chef credential verification; AE-D05 for ingredients, allergens and nutrition; AE-D03 for discovery; AE-D17 for publication and withdrawal; AE-D20 for attribution links; PR #1222 for signed-in access without a business; PR #1161 for made-to-order prepared dishes; #1126 roles reconciliation; architecture review before implementation.
