# AumFood Classification and Dietary Intelligence Framework

| Field | Value |
|---|---|
| Document ID | AE-D05 |
| Title | AumFood Classification and Dietary Intelligence Framework |
| Version | 0.1 draft |
| Revision date | 2026-12-21 |
| Responsible agent | Worker W3 (Operation Aum Ecosystem) |
| Approval status | Draft, awaiting founder approval |
| Related GitHub issues | #1252 (epic), #1250 (AumMarket), #1251 (AumChef), #1253 (Operation Aum Ecosystem), #1255 (Operation Quiet Prosperity), #1254 (AumGrowth), #1164 and PR #1174 (age restriction, fail-closed pattern) |
| Canonical home | `docs/ecosystem/AE-D05-aumfood.md` in aumbhinc/aumkeeper |
| Open decisions and dependencies | Allergen list and jurisdiction (counsel); nutrition reference source and licence; which traditional sources are cited; qualified nutrition, allergen and cultural advisors; preset wording reviewed by members of each tradition; storage of consumer preferences (consent design); AE-D03, AE-D04; AumTrust (verified claims); AE-D07 |

## 1. Status legend and scope

**Implemented** (code on `main`, cited), **Approved** (founder approval cited), **Proposed**, **Blocked**. No food ontology, allergen, nutrition, dietary or cultural-preference code exists on `main`. The only related structures are the product catalog and free-form product attributes (section 3). The product form already suggests free-text "Ingredients" and "Allergens" attribute keys for Grocery and Restaurant products (`api/static/js/product-master.js:4,11`; Cosmetics suggests "Ingredients" only, line 8), so some products may already hold such text; AumFood treats every existing value as unconfirmed until the owner confirms it. Every AumFood item below is Proposed or Blocked.

The founder direction in #1252 and #1253 sets fixed principles that this framework treats as requirements, not options:

- Inclusive, nonsectarian default experience.
- Traditional classifications carry transparent provenance and are never presented as medical or scientific claims.
- Consumers choose dietary and cultural preferences voluntarily and never have to disclose religion.
- AumKeeper never infers religious identity and never targets people by religion.
- No suppression of otherwise eligible foods by default.
- "Aum recommends. Humans approve. Stakeholders retain ownership."

This document is not medical, nutritional or legal advice. Allergen and labelling rules are flagged for counsel.

## 2. Problem and users

Shoppers who avoid allergens, follow a diet (vegetarian, vegan, gluten-free) or keep a cultural or religious practice (for example no onion and garlic, no root vegetables, fasting days) cannot filter products, recipes or menus across independent stores, because store data rarely records ingredients. Merchants and chefs who would serve these shoppers have no structured way to record what is in their food. Separately, the founder wants AumKeeper to offer classifications from Vedic and Ayurvedic culinary tradition (six tastes, guna, seasonal guidance) as cultural knowledge with clear provenance.

| User | Need |
|---|---|
| Consumer | Filter by allergens, diet and optional cultural preset; understand how sure the data is |
| Merchant owner | Record ingredients and allergens once; confirm them; be shown in relevant searches |
| Chef | Tag recipes from ingredients; have tags revalidated when a recipe changes |
| Platform staff and advisors | Maintain the ontology, review traditional tags and presets |

## 3. What already exists

| Capability | State | Evidence | Relevance |
|---|---|---|---|
| Product with name, description, category, brand, unit | Implemented | `domain.Product`, `internal/domain/product.go:48-59` | Foods attach to products by reference |
| Free-form attributes (key: value, 60 and 250 rune limits) | Implemented | `ProductMaster.Attributes`, `ParseAttributes`, `internal/domain/product_master.go:10-35` | Not suitable for allergens: untyped, unconfirmed, unversioned. The product form suggests free-text "Ingredients" and "Allergens" keys (`api/static/js/product-master.js:4,11`). Existing values may be imported as suggestions at claim level "estimated" only, and stay unconfirmed until the owner confirms them; filters never use them directly |
| Public product projection (allowlist of public fields) | Implemented | `PublicProduct`, `internal/repository/commerce.go:129` | Food facts become public only through an extended allowlist |
| Per-store search and category filter | Implemented | `PublicCatalogFiltered`, `commerce.go:186` | Dietary filters extend AumMarket search (AE-D03), not this per-store query first |
| Fail-closed restriction pattern for online sale | Proposed | Age restriction, #1164 and PR #1174 (open) | Same principle for strict dietary exclusions |
| Grocery industry page mentions food-safety checklists | Implemented | `api/handlers/industries.go:195-224` | Existing food-safety positioning is operational checklists only; no allergen feature exists |
| Owner decision engine | Implemented | `api/handlers/owner_decision.go` | Owner approval of Aum-suggested tags |
| Append-only audit | Implemented | `internal/repository/audit.go` | Who confirmed which allergen, when |
| Promotional consent per customer and channel | Implemented | `internal/consent/consent.go` | Model for explicit, withdrawable consent to store preferences |

## 4. Framework structure: two layers, never mixed

AumFood keeps two kinds of data in separate tables, separate UI sections and separate API fields.

### Layer A. Factual food data

Ingredients, nested ingredients, additives, allergens, nutrition, preparation method, cross-contact, and dietary exclusions derived from those facts (for example "contains no animal-derived ingredients according to declared ingredients"). Each fact carries a **claim level**:

| Claim level | Meaning | Shown as |
|---|---|---|
| unknown | No data | "Not provided" |
| estimated | Computed by AumKeeper (for example nutrition from reference data, or an Aum suggestion not yet confirmed) | "Estimate" with source |
| merchant_declared | The owner or chef entered or confirmed it | "Declared by [store]" |
| reviewed | A qualified reviewer checked the declaration against evidence | "Reviewed" with date |
| independently_verified | A third-party certificate or lab result is on file and checked (AumTrust) | "Verified" with certificate reference |

### Layer B. Traditional classifications

Six tastes (rasa: sweet, sour, salty, pungent, bitter, astringent), guna (sattvic, rajasic, tamasic), virya (heating or cooling), seasonal (ritu) tags and dosha-oriented culinary tags, plus other traditions' classifications if added later. Every traditional tag:

1. Has a **provenance** record: tradition, source text or school, edition or citation, and the reviewer who mapped it. A tag without provenance cannot be published.
2. Is displayed with a visible note, at least: "Traditional culinary classification from [tradition], cited from [source]. Shared as cultural knowledge, not medical or nutritional advice."
3. Is never used as a dietary safety filter, never combined with allergen or nutrition data in one claim, and never shown by default; the consumer opens a "Traditional classifications" section or chooses it as a browse lens.
4. May record disagreement between sources (for example an ingredient classed differently by two texts); both are shown with their citations rather than one being chosen silently.
5. Uses no language of diagnosis, treatment, cure, prevention or "balancing" a condition. Dosha tags describe culinary tradition ("traditionally described as warming") only.

## 5. Requirements

Slice IDs match #1252.

### AF01. Versioned food ontology (Proposed)

1. `foods`: canonical ingredients with synonyms, parent-child relations (for example "ghee" is a dairy product), and allergen membership.
2. Allergen set: at least the major allergens recognised in US law, with the exact list and labelling rules confirmed by counsel; extensible for others (for example mustard, sesame variants, celery) as non-regulatory options.
3. Nutrition reference values from a named public source (for example a government food composition database), with source and licence recorded. Choice is a founder decision.
4. The ontology is versioned; each product, recipe and tag references the ontology version it was evaluated under.
5. Traditional classifications live in their own tables (section 4, Layer B) referencing `foods`.

### AF02. Voluntary preferences and cultural presets (Proposed)

1. Default experience: neutral. No preset selected, no traditional tags shown, no foods hidden, no religious language.
2. Consumers may choose filters: allergens to avoid, diets (vegetarian, vegan, eggless, gluten-free, and so on), custom ingredient exclusions.
3. Named presets are offered as optional shortcuts, labelled by practice rather than identity where possible, for example "Hindu vegetarian (common practice)", "Jain (no root vegetables, no onion or garlic)", "Buddhist vegetarian (common practice)", "Sattvic", "Halal-conscious", "Kosher-conscious", "Ekadashi fasting". Presets are named by the founder with advisors from each tradition (decision needed); the list is not limited to Indic traditions.
4. Every preset is only a starting set of filters. The consumer sees exactly which exclusions it applies and can add or remove any of them. The text says practices vary between families, communities and regions.
5. Fasting and festival preferences: optional, date-bound, chosen by the consumer (for example "fasting-friendly foods today"); never switched on automatically.
6. A preset choice is a filter, not a statement of identity. The UI never asks "What is your religion?"
7. "Halal" or "Kosher" as a product claim requires an independently verified certificate (AumTrust); a preset that uses them filters on verified claims only and says so.

### AF03. Ingredient-level matching and allergen safety (Proposed)

1. Matching expands nested ingredients and additives through the ontology (for example "whey" matches dairy).
2. Strict exclusions (allergens and any filter the consumer marks strict) **fail closed**: an item whose relevant data is unknown, estimated or unconfirmed is not shown as matching. It may be shown in a separate "Not enough information" group so it is not suppressed silently.
3. Allergen data must be confirmed by the business owner (or an admin, decision needed) before any allergen filter treats it as data. Aum and chefs may suggest; suggestions stay "estimated" until the owner confirms. Each confirmation is audited with who and when, and expires when the product or recipe changes.
4. Cross-contact ("made in a kitchen that also handles peanuts") is a separate owner-declared field; unknown cross-contact is shown as unknown.
5. **Filters never promise safety.** Every filtered result and every product page with allergen data carries a notice, at least: "Based on information provided by the store. Recipes and suppliers change and cross-contact can occur. If you have a food allergy, confirm with the store before buying." Words such as "safe", "allergen-free" or "guaranteed" are not generated by AumKeeper.
6. Substitutions: a recipe may list substitutions; a substitution changes the evaluated result only when the consumer selects it.

### AF04. AumChef tagging and AumMarket search (Proposed)

1. Recipe tags are computed from ingredient lines; the chef confirms; a store selling a kit or prepared dish confirms for its own product (store confirmation is what allergen filters use for purchasable items).
2. Any change to a recipe version, ingredient line, product ingredients or ontology version marks dependent tags "needs revalidation" and removes them from strict filters until re-confirmed.
3. AumMarket (AE-D03) exposes dietary filters across recipes, groceries, meal kits and prepared foods; traditional tags are available as an optional browse lens, never as a ranking factor in default search.

### AF05. Cultural calendar and seasonal collections (Proposed)

1. Optional collections (for example "Navaratri fasting foods", "Ramadan iftar", "Lunar New Year", "winter warming foods") curated with provenance and regional variation noted.
2. Shown only when the consumer opens or subscribes to them; no default banner tied to a religious calendar; no hidden ranking preference.
3. Merchants may opt products into a collection; inclusion needs owner approval.

### AF06. Review, safety, privacy and testing (Proposed; publication of traditional tags and presets Blocked on advisor review)

1. Qualified advisors: a nutrition or food-safety professional for Layer A rules, and cultural advisors from each tradition for Layer B and presets. Names and engagement are founder decisions; no compensation is implied.
2. Staging tests for fail-closed behaviour, revalidation, provenance requirement, neutral default, accessibility, tenant isolation and audit.

## 6. Data model sketch (Proposed)

```
food_ontology_versions  id; released_at; notes
foods                   id; ontology_version_id; name; synonyms text[]; parent_ids int[]
allergens               id; code; label; regulatory bool; jurisdiction
food_allergens          food_id; allergen_id
nutrition_reference     food_id; source; source_version; per_100g jsonb

product_food_facts      (per workspace; owner data)
  workspace_id; product_id; ingredients jsonb (food_id or free text, nested)
  allergens_contains int[]; cross_contact int[]; preparation text
  claim_level; confirmed_by; confirmed_at; ontology_version_id; stale bool

traditional_sources     id; tradition; title; edition; citation; notes
traditional_tags        id; scheme (rasa|guna|virya|ritu|dosha|other); value
food_traditional_tags   food_id; tag_id; source_id; mapped_by; reviewed_by; note

dietary_presets         id; name; description; exclusions jsonb; advisors_note; version

consumer_food_preferences  (only if the consumer chooses to save; see privacy)
  id; subject (browser-local by default, or account id); filters jsonb; created_at
```

Traditional tables have no foreign key into allergen or nutrition tables, so a query cannot combine them into one claim by accident.

## 7. Permissions and tenant isolation

| Action | Owner | Admin | Member | Chef | Platform staff and advisors | Consumer |
|---|---|---|---|---|---|---|
| Enter or edit product food facts | yes | yes | Decision needed | no | no | no |
| Confirm allergens for a product | yes | Decision needed | no | no | no | no |
| Tag own recipe | n/a | n/a | n/a | yes | no | no |
| Maintain ontology, traditional tags, presets | no | no | no | no | yes, with review | no |
| Choose filters and presets | n/a | n/a | n/a | n/a | n/a | yes |

Product food facts are workspace data, read only inside the workspace and published only through the AumMarket allowlist. No cross-tenant reads.

## 8. Privacy

1. Dietary and cultural preferences can reveal religion or health, so they are treated as sensitive.
2. Default: preferences live in the browser only (URL-free local storage or a session), not on the server. Filter values are never put in URL query strings that are logged or shared; shareable filter links require an explicit "copy link" action with a warning.
3. Saving preferences to an account requires explicit consent with a plain explanation, can be withdrawn, and deletes the data on withdrawal.
4. Preferences are never shared with merchants, chefs or advertisers, never used for messaging or ranking outside the consumer's own search, and never used to build segments. Merchants see only aggregate filter usage with small counts suppressed, and never by preset name tied to a religion.
5. No inference of religion, ethnicity or health from purchases, searches or names. No covert targeting.
6. Privacy notice changes go to counsel.

## 9. Non-goals

Medical or therapeutic advice; personalised diet plans; dosha quizzes or diagnosis; regulatory nutrition labels; certifying halal, kosher or organic status ourselves; hiding foods by default; inferring anyone's beliefs.

## 10. Acceptance tests

1. Default search shows no traditional tags, no preset, and hides nothing.
2. A traditional tag without a provenance record cannot be published (database constraint and test).
3. Every rendered traditional tag shows its citation and the "not medical advice" note.
4. An allergen filter excludes items with unknown or unconfirmed allergen data from matching results; they appear only under "Not enough information".
5. An Aum-suggested allergen is not used by filters until the owner confirms; the confirmation is audited.
6. Editing a product's ingredients marks its confirmation stale and removes it from strict filters.
7. Nested ingredient "whey" triggers the dairy exclusion.
8. No generated text contains "safe", "allergen-free" or "guaranteed".
9. A preset can be customised; the applied exclusions are listed.
10. No page asks for religion; no server log or URL contains saved preference values.
11. Recipe change triggers revalidation of dependent kit tags.

## 11. Metrics

Share of food products with owner-confirmed allergen data; share with ingredient data; filter usage (aggregate); "Not enough information" rate; revalidation backlog; reports of incorrect allergen data (target zero, investigated individually); preset customisation rate. No metric segments people by tradition.

## 12. Open founder decisions

1. Allergen list and jurisdiction (counsel).
2. Nutrition reference source and licence.
3. Traditional sources to cite and the scholars or advisors who map them.
4. Preset names and which traditions are included at launch; advisors from each.
5. Whether admins may confirm allergens.
6. Whether account-saved preferences are offered at all in MVP.
7. Whether "Halal-conscious" and "Kosher-conscious" presets ship before verified certificates are supported.

## 13. Dependencies

AE-D03 (search and listing allowlist); AE-D04 (recipes); AumTrust (reviewed and independently verified claims, certificate checking); AE-D07 (advisor and chef capacities under Operation Aum Connect, #1182); AE-D17 (publication and withdrawal); counsel review of allergen notices and privacy; architecture review before implementation.
