# Audit #1098: the five ways to create a store

| | |
|---|---|
| **Purpose** | What exists today for each of the five store creation paths of Operation Aum Storefront (Founder Executive Order 022, #1098), what is missing, and the slices that close the gaps |
| **Owner** | Engineering (Fable). The founder decides the items under "Founder decisions" |
| **Status** | Audit of code only. Nothing here was checked on production |
| **Last verified** | 18 Dec 2026, against `main` at `bb928b6`, the commit production runs (deploy logged on #776, 14:40Z) |
| **Sources** | The code paths cited below; issues #1098, #889, #870, #871, #866; the open issue list read on 18 Dec 2026 |

Words used as Order 016-B defines them: **on main** means merged, **deployed** means production runs it, **verified** means someone saw it work on production, signed in. "On main" below also means deployed, because production runs `bb928b6`. None of it is verified by this audit.

## Summary

| Path | On main today | Missing | Issues |
|---|---|---|---|
| 1. Owner self-service | Sign-up, business setup, store address, pickup hours, logo and banner, choosing products, private preview, launch checklist, publish and unpublish | One page that offers the ways to start. Production verification of the whole journey | Existing: #142, #537, #936, #980. New: #1101 |
| 2. Store Studio | Draft kept apart from the live store, 6 accents, 3 type sizes, section order, hero, navigation, categories, search text, one promotion, publish, history, rollback | Templates by kind of business: every store starts from one default look | Existing: #925 to #929 (code on main, issues open). New: #1102 |
| 3. Aum AI | One product drafted from one photo; a supplier invoice photo read into purchase lines; a validator for store copy written by a model | The validator is not connected to any page. Nothing drafts a store from business information, and nothing reads a menu or catalog into several products | Existing: #644, #930. New: #1103 |
| 4. Store migration | Spreadsheet import with preview and confirm, AumKeeper's own columns only | Export files from other systems. No connection to Shopify or Square exists, and none is claimed | Existing: #627. New: #1104. #322 is proposed for closing as not planned |
| 5. Developer creation | Private unclaimed business, info, hours and items edited by platform admins, private preview, emailed single-use claim link, claim that keeps the data, owner review and activation, owner-granted support access with revocation | Platform admins cannot reach the pages in every case (#889). The only import is one built-in menu. The preview is a plain list, not the storefront. Production verification | Existing: #889, #870, #871, #943. New: #1105, #1106 |

## 1. Owner self-service

- Sign-up and first business: `/onboarding` (`api/handlers/onboarding.go`), then `/setup/business` (`api/handlers/business_setup.go`, #936).
- The store: `/online-store` (`api/handlers/merchant_store.go`) holds the address, pickup hours, store details, logo and banner, the launch checklist, and the publish and unpublish actions. `/online-store/products` chooses what is sold online. `/online-store/preview` shows the owner their store while it is still private (#391).
- The dashboard links to the launch checklist (`api/templates/dashboard.html`).
- Gap: there is no page that says "here are the ways to start a store". Each path has its own address and the owner has to know it. #1101.
- Owed: the journey from sign-up to a first sale has not been walked on production by a person (#537, #142).

## 2. Store Studio

- `/online-store/design` (`api/handlers/store_studio.go`): save, discard, publish and rollback of a design draft (#932, #934). The owner publishes exactly the draft they previewed, and any earlier published look can be restored.
- What a design can hold is fixed by `StoreTheme` (`internal/domain/store_theme.go`): choices from approved sets and short plain text. It cannot hold markup, addresses, prices, stock or checkout settings, whether it comes from a form or from Aum.
- Gap: no template. A search of the Studio handler, repository and domain code for a template or preset found none. #1102 adds templates as named `StoreTheme` values, which needs no new table.
- #925 to #929 (hero, navigation, categories, search text, promotion) have code on main and are still open. Each needs its acceptance checked and then closing or a stated remainder.

## 3. Aum AI

- `POST /assistant/product-photo` drafts the details of one product from one photo, for owners, admins and members (`api/handlers/product_photo.go`).
- `/assistant/invoice-photo` reads a supplier invoice into editable purchase lines and stores no photo (`api/handlers/invoice_photo.go`). It is about receiving stock, not about the store.
- `DecodeStoreStudioDraft` (`internal/assistant/store_studio_draft.go`) validates a store name and description written by a model. Nothing calls it outside its own file and tests: no route or tool uses it.
- The tools Aum can run are `gross_profit`, `product_photo`, `propose_memory`, `recall_business_context`, `record_sale`, `reorder_list`, `sale_draft_status` and `supplier_invoice`. None of them touches the store's design or creates a catalog.
- Gaps: drafting the store from business information is #930 (under #644), and its first slice is to connect the validator above to the Studio draft. Reading a menu or catalog into several products has no issue, so #1103.
- In both, Aum writes a draft and the owner approves. Nothing is published by Aum.

## 4. Store migration

- `/products/import` (`api/handlers/import_products.go`, `internal/services/catalog_import.go`): upload a CSV, preview, then add what is new. The file input accepts CSV only, with AumKeeper's own column names.
- AumKeeper does not integrate with Shopify (founder decision, December 2026, recorded in `docs/commerce-release-scope.md`), and no Go code talks to Shopify or Square. Two tables from migration `202612112145_shopify_connections` are unused. #322 (read-only Shopify sync) is still open and `docs/obligations-register.md` proposes closing it as not planned.
- Gap: an owner leaving another system cannot upload that system's export file. #1104 maps the Shopify and Square product export files into the existing preview. It is a file upload, which is consistent with the decision above: it connects to nothing and helps an owner move to AumKeeper.

## 5. Developer creation and handover

What a platform admin (an address in `ADMIN_EMAILS`) can do on main, with the test that covers it:

| Step of the golden path | Where | Test |
|---|---|---|
| Create private workspace | `POST /admin/prospects` | `TestAdminProspectsCreateImportPreviewIdempotentAndPrivate` |
| Generate storefront | `POST /admin/prospects/{id}/import-delfina` only: one built-in menu | same |
| Customize | `/admin/prospects/{id}/edit`: business info, hours, items with reference prices | `TestAdminProspectsEditInfoHoursItems` |
| Preview | `/admin/prospects/{id}/preview`: a plain list, admin only, noindex | `TestAdminProspectsNonAdminDenied` |
| Demonstrate to owner | On the admin's own signed-in device. There is no link to share | none |
| Send invitation | `POST /admin/prospects/{id}/claim`: emails a link that works once and expires in 7 days; the admin must tick a box that says an email is sent now | `TestOwnerClaimInviteEmailOnlyAndAdminGate` |
| Transfer ownership | `/claim/{token}` | `TestOwnerClaimSucceedsOnceAndPreservesData`, `TestOwnerClaimConcurrentExactlyOne`, `TestOwnerClaimExpiredReplacedAndAlreadyMember` |
| Owner approval | `/review-business`: the owner sets their own selling prices | `TestOwnerReviewPricesAndActivation` |
| Publish | `POST /review-business/activate` publishes the priced items and turns the store on. Only the owner can | same |
| Delegated access | `/support-access`: the owner grants `info` and/or `catalog` for 7 or 30 days and can revoke | `TestSupportAccessScopesRevokeExpiry`, `TestSupportAccessOnlyOwnerAndOnlyOwnWorkspace` |
| First sale | A pickup order on the published store, paid at pickup. Whether production accepts orders depends on `STOREFRONT_ORDERS_ENABLED`, which this audit did not read | `TestGuestCheckoutReleaseGates` |

Findings:

- **Reaching the pages (#889).** Every `/admin` page is wrapped in `RequireWorkspace` (`cmd/myapp/main.go`, the `pages` wrapper). A signed-in person with no business is sent to `/onboarding` (`api/handlers/session.go`), so a platform admin account that owns no business cannot open `/admin/prospects`. No page or menu links to it: the address appears only in the tool's own pages and in the deploy smoke check. The session that claimed #889 is fixing this.
- **An owner can hold one business.** The invitation is refused when the address already belongs to a business (`ErrAlreadyMember`). An owner with a second location or a second business cannot be handed another store today.
- **Only one catalog can be loaded.** The import button loads the built-in Delfina's Kitchen menu and is shown on every row. #1105 replaces it with a file upload.
- **The preview is not the store.** It lists items; it does not render the storefront or any design, and Store Studio works only on the signed-in person's own business. #1106.
- **The reference price rule holds.** Imported prices are stored as unconfirmed references. Nothing in the admin tool sets a selling price, publishes, turns ordering on or creates an order (`internal/repository/support_delegation.go`).

## Order of work

Phase 1, existing issues, in this order: #889, then the production verification owed on #870, then the release gate #871 with its slice #943.

Phase 2, after phase 1. Each slice is in milestone "D09 · Store creation — five paths, one entry":

| Slice | Path | Minutes | Depends on |
|---|---|---|---|
| #1101 One "Create your store" page | all | 22 | #889 for the admin link |
| #1105 Upload a catalog file into an unclaimed business | 5 | 33 | #889 |
| #1106 Private preview shows the real storefront and its design | 5 | 33 | #889 |
| #1102 Store Studio templates | 2 | 33 | none |
| #930 Edit the store draft by asking Aum (existing) | 3 | 33 | none |
| #1103 Menu or catalog photo into product drafts | 3 | 33 | none |
| #1104 Product export file from Shopify or Square | 4 | 33 | none |

The developer path comes first after the entry page because the order's definition of victory starts with it.

## Founder decisions

These are business policy or need access engineering does not have:

1. **Platform administrator address.** Changing `ADMIN_EMAILS` on production needs Fly access. The steps are written on #889: add the new address, sign in with it and open `/admin/prospects`, and only then remove the old one.
2. **A test recipient** for the claim invitation in #871: an address the founder controls that owns no AumKeeper business.
3. **Signed-in production verification** for #870 and #871: a person signed in on production, or a `SMOKE_SESSION` for the deploy check.
4. **Demonstration at a distance.** Today a demonstration happens on the admin's device. A view-only link that expires would let an owner look on their own phone before any invitation. Not built. #1107 (an onboarding package page per prospect, claimed by Duet at 20:08Z on 18 Dec 2026) describes a "private demo link": whether that link can be opened by someone who is not a platform admin is the decision here.
5. **Who is a developer.** Today only platform admins can prepare a store for someone else. Letting outside developers do it is a new kind of account and a policy decision. Not built, no issue filed.
6. **A second business for one owner.** See "An owner can hold one business" above.

## Not checked

- Production: no page was opened signed in, and no production setting or secret was read.
- Whether email delivery works for the claim invitation (see `docs/email-deliverability.md`).
- The acceptance criteria of #925 to #929 against their code.
