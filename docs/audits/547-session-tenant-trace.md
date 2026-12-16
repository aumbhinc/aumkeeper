# Audit #547: session recovery and tenant boundaries

Trace of the current build (main at 5c80c43). All records are synthetic; the tests run against CI's disposable Postgres (`TEST_DATABASE_URL`). Status: supported, partial or missing. The policy tables and the role matrix live in `docs/tenant-isolation-audit.md`; this file maps each acceptance criterion to its evidence.

## Acceptance criteria

| # | Criterion | Status | Evidence |
|---|---|---|---|
| 1a | Sign-in, reset, expiry, reauthentication traced against policy | Supported | There are no passwords; the email link is both sign-in and recovery. Policy table in `docs/tenant-isolation-audit.md` ("Sessions, sign-in links and invitations"). Tests: `TestSignInLinksAndSessions` (use once, 30 minutes, confirm step, expired link, session expiry and renewal, sign-out deletes the session), `TestSignInLinkLimitsHoldUnderConcurrency` (concurrent replay creates one session, rate limits), `TestInviteLinkExpiryAndRace`, `TestOnboardingFlow`, `TestStoreLogin` (PIN session idle end). |
| 1b | Old sessions end when access ends | Supported | A session stays with the business it signed in to, and ends with that membership or business: `TestSessionStaysWithItsBusiness` (`internal/repository/session_business_pin_test.go`). |
| 1c | Sign out of all devices | Missing | Not built. Tracked by #468. |
| 2a | A stale form posted after the session moved to another business writes nothing in either business | Supported for forms that name a record | `TestAudit547StaleFormAfterSessionMoves` (`cmd/myapp/audit_547_stale_form_test.go`): forms rendered for A, posted with B's session on the same browser: customer edit and delete, stock change, ledger delete, invoice payment, order from A's ids. Both businesses unchanged; a control with A's own session shows the same payloads are valid. Also `TestOrderIgnoresForeignCustomerAndProduct`. Main has no business switcher (one login, one business), so "switching" is a sign-out and a different sign-in in one browser. |
| 2b | A blank create form (new customer, expense, settings) left open across the change | Supported (#841) | Every POST form on a signed-in page carries a hidden `_business` field, added by the renderer (`render.BindForms`), and the page's fetch and XHR writes send `X-AumKeeper-Business` (`api/static/js/business-binding.js`). `RequireWorkspace` refuses a write that names another business with 409 and writes nothing. `TestBusinessBindingStopsBlankFormsCrossingBusinesses` (`cmd/myapp/business_binding_test.go`): new customer, new expense and the time zone setting rendered for A and posted with B's session are refused and neither business changes; B's own binding saves. A write that names no business (a page rendered before #841) keeps the old behavior for one release; see `docs/tenant-isolation-audit.md`. |
| 2c | No cached records shown after the change | Supported (reviewed, no dedicated test) | Signed-in pages send `Cache-Control: private, no-store` (`RequireWorkspace`, `api/handlers/session.go`); the service worker caches nothing; the checkout draft key is scoped to workspace and person (`api/templates/addorder.html`, `TestOrderIgnoresForeignCustomerAndProduct`). Real-device check is in #842. |
| 3a | Server authorization after role removal | Supported | `TestRoleMatrix` (`cmd/myapp/role_matrix_test.go`), matrix in `docs/tenant-isolation-audit.md`; `TestSessionStaysWithItsBusiness`; `TestInvoiceReversalRoles` (#718); `TestDashboardSidebarFollowsRoles` (#745). |
| 3b | Server authorization after plan downgrade or trial end | Supported | `TestAudit547PlanDowngradeRefusesAumKeepsManualData` (`cmd/myapp/audit_547_plan_downgrade_test.go`): subscription canceled, plan changed to free, card trial ended, sign-up trial ended. With the same sessions (no new sign-in), Aum's command, drafting, photo and tool routes answer 402 for owner and member and the model is not called; a second business still on Intelligent is unaffected; the customer record, products, invoices and dashboard stay readable, the owner's export works and a member's export is still 403 (role, not plan); an owner's manual save lands. Also `TestRoleMatrix` (ended trial), `TestFreeForeverWithIntelligentFirstMonth`. |
| 3c | `/data/time-zone` after the trial | Supported (settled) | The 14 Dec note meant the owner's time zone save once the trial had ended. Since #730 every manual save keeps working on Free. The same test saves a zone as owner under each downgrade, refuses a member with 403 and leaves the other business unchanged. |
| 3d | Pending background work follows role and plan | Partial | Roles: `TestBackgroundWorkFollowsRoleChanges` (#768), table in `docs/tenant-isolation-audit.md`. Plan: the daily digest stops after a trial and invoice reminders do not. Owner decision, not changed. **Gap #843.** |
| 3e | Aum specialist and executor paths (not reachable in production yet): reading others' drafts by id, role re-check in `Begin`, plan check in the executor | Missing, not live | Nothing outside tests imports `internal/aum`. Tracked by #643 and #695. The sale-draft author rule shipped in #798 and the guide budget per business in `TestGuideBudgetIsPerWorkspaceInsideTheSharedBudget` (#827). |
| 4a | Expected vs observed, revision, sanitized evidence | Supported | This file, the audit doc and the test names above. |
| 4b | Defects linked with reproduction; repeatable regression check | Supported | Defects found along the way were fixed in #709, #718, #707, #715, #745, #798, #827 (see the 14 and 15 Dec comments on #547). The new tests run in CI. Open gaps are #842, #843, #468, #643. |
| V | Repeat on mobile after backgrounding and restoring | Missing (human only) | Needs a person with a phone. **#842.** Not claimed here. |

## Defects found in this pass

None. No cross-business read or write and no paid feature reachable after a downgrade.

## Gap issues

- #841: bind each form to its business before a switcher ships (2b). Done; see 2b above.
- #842 (new): human check of background and restore on a phone (V, 2c).
- #843 (new): digest and invoice reminders on Free (3d).
- #468 (existing): sign out of all devices, multiple businesses per login (1c).
- #643, #695 (existing): Aum specialist access and delegated authority (3e).
