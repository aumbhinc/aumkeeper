# Engineering obligations reconciliation

| | |
|---|---|
| Purpose | Reconcile open milestones, open issues and open pull requests of `aumbhinc/aumkeeper` against merged work, the #776 ledger and the founder executive orders, so that every remaining obligation has one owner and one next step. |
| Owner | Engineering commander (Fable) for engineering items; the founder for the items in "Founder actions" (single list kept on #1073). |
| Status | draft |
| Last verified | 2026-12-18 (GitHub REST API, read-only; `main` at `59b8c84`, the #1071 merge) |
| Sources | `GET /milestones?state=all` (31), `GET /issues?state=open` (191 issues), `GET /pulls?state=open` (9), `GET /pulls?state=closed` (636 closed, 618 merged), events and comments of all 191 open issues, 339 comments on #776 (last one 05:07Z 18 Dec), #1073, #1046, #1048, #1060, #1061, `docs/` and `AGENTS.md` on `main`. |

Nothing here was changed on GitHub. Every "suggested action" below is for the engineering commander or the founder to take.

> **Update, 18 Dec 2026 about 05:40Z:** release train 9 (#1075) merged after this was written. #1072, #1070, #864, #996 and #1074 are now on `main`; their deploy was not checked here. Rows that cite them as open or under implementation are one step behind.

## 1. Summary counts

| Item | Count |
|---|---|
| Milestones | 31: 21 open, 10 closed |
| Open issues | 191 (190 work items plus the #776 ledger); 5 have no milestone (#776, #1046, #1048, #1049, #1073) |
| Open issues by label | P0 56, P1 28, P2 7, owner-action 21, launch-blocker 14, epic 7 |
| Open issues referenced by at least one merged PR | 96 |
| Open issues with a merged PR that says `Closes #N` | 15 (14 reopened under Order 016-B on 17–18 Dec, plus #529, reopened by design on 13 Dec) |
| Merged and deployed, waiting only for a production check | 15 (section 4.1) |
| Likely done or done except a narrow remainder: verify, close or re-scope | 9 (section 4.2) |
| Issues whose last status comment says "not merged" but the PR is merged | 16 (section 4.3) |
| Open milestones needing a fix | 9; closed milestones still describing live work: 8 (section 5) |
| Duplicate or overlapping issue groups | 14 (section 6) |
| Obsolete or contradictory open issues | 6 issues with the superseded $500 Specialist price or "Standard" plan name; 4 more contradicted by founder decisions (section 6.2) |
| Open pull requests | 9: Train 9 has 4 (#1072, #1070 ready; #864, #996 draft); held for #46: 2 (#1014, #1019); held drafts: 3 (#979, #977, #844) |
| Founder-only actions | 22 rows (section 2), all already on #1073 except branch protection evidence and the Train 9 unlock |

## 2. Founder actions

These need a credential, a DNS or account change, money, a legal or commercial decision, or a production drill. Engineering cannot do them. The authoritative list is #1073; this table adds what each one unblocks.

| # | Action | Issue / PR | Unblocks |
|---|---|---|---|
| 1 | Run the database restore drill (`FLY_RESTORE_DRILL_TOKEN` in a `restore-drill` environment, workflow "Restore drill (manual)", modes `check` then `full`) | #46 (workflow merged in #1041, Train 7) | #1014, #1019 (held money PRs); #1048 clean slate; #548 criterion 2; #614 first monthly run; closed milestone 10 "Phase 0" done-criteria |
| 2 | Add the `SMOKE_SESSION` repository secret (dedicated smoke workspace) | #613 | Signed-in deploy smoke checks; the 15 "deployed, not verified" issues in 4.1 |
| 3 | Or verify the 15 issues in 4.1 by hand and post what was seen | #870, #900, #906, #925–#927, #929, #936, #939, #951, #953, #954, #969, #973, #980 | Closing them; milestone 32 |
| 4 | Confirm the production clean slate list, after action 1 passes | #1048 | Operation Clean Dawn Article IV; note #936 needs a first owner after the reset |
| 5 | Protect `main` (required checks listed on #1073; no required approvals) | #1073 §3 | Enforces one-lock integration |
| 6 | Approve or decline Specialist orders at $690/week per location | #979 (draft), #639 | Specialist checkout; #141 price IDs |
| 7 | Decide the legal entity: whether and where to incorporate, registered name, state, mailing address | #41, #146 | 7 open audit findings in #1072; legal page publication |
| 8 | Counsel review of privacy policy, terms and rewards programs | #41, #146, `docs/rewards/approvals.csv` | #146 signoff; Later-milestone rewards epic #370 |
| 9 | Custom domains: create `FLY_API_TOKEN` on staging, set the custom-domain variables, provide a test subdomain | #1060, #1059 | D08 staging proof; #1058 sign-off; milestone 34 (due 23 Dec) |
| 10 | Stored staff SSN data: keep or remove, after legal/payroll retention check (no irreversible deletion before that; `db/maintenance/purge_staff_ssns.sql` exists on `main`) | #156 (and closed #42) | Closing #156 |
| 11 | Support procedure: hours, response targets, who answers the support mailbox | #146 | One open audit finding |
| 12 | Security sign-off on `docs/tenant-isolation-audit.md` (who, when) | #1073 §4 | One open audit finding |
| 13 | Approve or park the remaining work packages of `docs/aum-intelligence-design.md` | #1073 §4 | One open audit finding |
| 14 | Automated Stripe billing: turn on or keep off (off by founder order) | #141, #38 | Live billing verification |
| 15 | DNS wildcard and certificate for `<slug>.aumkeeper.com` | #893, #977 (draft) | Shop subdomains |
| 16 | SPF, DKIM, DMARC for the sending domain, then two inbox tests | #40 | Deliverability; one open audit finding |
| 17 | Copy the alert email settings into repository secrets | #45 | Failed-deploy alerts |
| 18 | Choose a managed Postgres with point-in-time recovery (spend) | #606 | #46 long-term; Launch Ready |
| 19 | Evidence for the eight production configuration gates | #38 | Launch Ready |
| 20 | Staging app: create it and set `STAGING_ENABLED=true` | #612 (code merged in #716) | #612 criteria 1–2; D08 staging proof |
| 21 | Launch rehearsal, release gate, legal/support signoff | #47, #145, #146 | Launch Ready |
| 22 | Beta and pilots: 3–5 shops, weekly feedback routine, the two named pilots, positioning, commerce scope, annual billing, cancellation flow | #58, #149, #59, #942, #943, #150, #151, #417, #418 | C1–C4 milestones |

Not founder-only, but blocking: the D08 session has not posted an UNLOCK on #776 after merging #1071 (05:16Z 18 Dec; last #776 entry 05:07Z). Train 9 is waiting on that UNLOCK.

## 3. Open pull requests and their obligations

| PR | State | Serves | Hold / queue | Notes |
|---|---|---|---|---|
| #1072 | ready | #1046 (EO 015-A, 019) | Train 9 | Resolves 29 of 36 audit findings in the docs; adds `docs/development.md`, `docs/environment-variables.md`, `docs/roles.md`. 7 findings wait on founder items 1, 7, 11, 12, 13, 16 and production gate evidence. Removes the $500 and "Standard" references from docs. Build & test still running at check time. |
| #1070 | ready | #1046 (EO 019); also covers the footer criterion of #865 | Train 9 | Footer "© AumKeeper" (main still renders "© AumKeeper, Inc." in `api/templates/partials/site.html:315`), $690 in `.env.example`. |
| #864 | draft | #527 criterion 4 | Train 9 | Read-only pickup record check; draft only because it was not compiled locally. |
| #996 | draft | `Closes #961` | Train 9 | Three Aum tools through the durable executor. |
| #1014 | ready | #938 part 2 | Held for #46 | Partial payments and refunds; touches money tables. |
| #1019 | ready | #578 | Held for #46 | Moving-average cost to 4 decimals. |
| #979 | draft | #639 (no `#` link in body) | Held: founder item 6 | Makes Specialist orderable at $690/week per location. |
| #977 | draft | #893 | Held: founder item 15 | Shop subdomains; merging turns them on. |
| #844 | draft | #695, #643 | Not picked up (Fable, #776 05:07Z) | Registers no tool; no customer effect. Decide: finish or close. |

## 4. Mismatches between issues and merged work

### 4.1 Merged and deployed; waiting only for a production check (Order 016-B)

All 15 were merged by a release train and are in production. Each issue states the exact signed-in check left. They close on founder item 2 or 3.

| Issue | Milestone | Merged PR (train) | Extra condition |
|---|---|---|---|
| #870 | D06b | #886, #887 | Needs a business that came from an ownership claim |
| #900 | D02 | #1000 (T1) | |
| #906 | D02 | #1037 (T4) | Status comment, not reopened |
| #925, #926, #927 | D05a | #1007, #1003, #1004 (T2) | |
| #929 | D05a | #1002 (T5) | |
| #936 | D06 | #1015 (T1) | Needs a first-time owner, which interacts with the #1048 reset |
| #939 | D06 | #989 (T1) | Admin account |
| #951 | Aum Agent (32) | #968 (T1) | Also needs a browser test or a recorded waiver (engineering) |
| #953 | D04 | #1005 (T2) | |
| #954 | D04 | #1006 (T6) | |
| #969 | D04 | #971 (T4) | |
| #973 | Aum Agent (32) | #974 (T6) | |
| #980 | D06 | #981 (T1) | |

Ordering risk: #870, #894 and #928 were checked against existing production stores. If the #1048 clean slate runs first, these checks need a new store.

### 4.2 Likely done, verify and close (or re-scope)

| Issue | Evidence | Remaining per issue or PR text | Suggested action |
|---|---|---|---|
| #567 AI approval and duplicate posting | Slices #912, #913 closed; #603, #722, #1035 merged; `docs/audits/567-duplicate-posting-audit.md` on `main` | None stated after #1035 | Verify the three criteria against #1035; close |
| #694 Action coverage matrix and CI gate | #714 merged (manifest + CI gate); slices #908, #915 closed | #714: typed tools for 84 `blocked:no-typed-tool` actions | Close as delivered; move the 84 actions to their own issue |
| #59 Weekly feedback triage | Slice #941 closed | Routine must actually run weekly (owner-action) | Founder confirms the routine; close |
| #141 Stripe lifecycle | Slice #937 closed (manual invoicing) | Automated billing off by founder order; body still says $500 | Re-scope to "when automated billing is turned on"; hold under founder item 14 |
| #614 Incident playbook and monthly routine | #717 merged (playbook, routine); first run notes posted 14 Dec | Owner parts of the first run: restore rehearsal, alert test | Close when founder items 1 and 17 are done |
| #412 Accessibility signup to first sale | #560, #720, #877 merged | #877: VoiceOver, TalkBack, NVDA on real devices; 200% zoom on a device | Narrow to the real-device check (human) |
| #548 Interrupted transactions and recovery | #755 (restore drill in CI), #1021 (interrupted sales and retries) merged | Restore of production data depends on #46 | Close after #46 passes |
| #541 Staff invitation to access removal | #770, #787, #1025 merged; every named defect fixed | Criterion 2 (overnight shift with break) evidence not posted | Post evidence; close |
| #529 Pickup status emails and escalation | `Closes #529` in #563 (reopened by design), #825 merged | Accepted/delayed/action-required emails waited on #530; #1027 (part of #530) now merged | Re-check criterion 2 against #1027; close or narrow |

### 4.3 Issue status is out of date (PR merged, last comment says not merged or only "claimed")

#455 (#1020), #586 (#1030), #538 and #457 (#1016), #541 (#1025), #544 (#1022), #548 (#1021), #903 (#1024), #914 (#1026), #567 (#1035), #812 (#1017), #831 (#1018), #530 (#1027), #531 (#1028), #465 (#1039), #938 (#970). All 16 PRs merged on 17–18 Dec (Trains 4–8). Each PR body says it is partial (`Part of`/`Refs`), so the issues stay open, but each needs a status line with what is left.

## 5. Milestone fixes

| Milestone | Problem | Suggested action |
|---|---|---|
| 17 "1 · Working Today" (open) | 0 open, 5 closed; due 15 Dec passed | Close |
| 33 "Aum Agent — Projects and artifacts" (open) | 0 open, 1 closed; Delivery 3 not started | Close, or mark parked in its description |
| 32 "Aum Agent — Intelligent Business Workspace" (open) | Both open issues (#951, #973) merged and deployed, waiting for the production check | Close after 4.1 checks |
| 25 "D05b · Store Studio — approved publishing" (open) | Only open item is epic #644, whose open slices (#925–#930) are in D05a | Move #644 out (no milestone or D05a); close D05b once its own slices are verified |
| 1 "C4 · 100 paying businesses" (open) | 19 closed product issues (#162, #233, #355, #390, #392, #403, #406–#409, #427–#436) filed under a commercial milestone that "closes only on verified payments"; shows 95% done with 0 verified payments | Move the closed product issues to their delivery milestones, or note it in the description |
| 29/30/31 "C1/C2/C3" (open) | Commercial gates mixed with product and founder work (#141, #731, #842, #843, #865, #700, #418, #417) | Keep only the gate issues (#944–#946) and acquisition work; move the rest |
| 9 "4 · Aum" (open) | Second scheme beside D02–D04; holds P1 Aum epics whose only PRs are `[WIP]` foundations (#658–#663) | Merge into the D-series or "Later" |
| 18 "2 · Launch Ready" (open, 24) and 19 "6 · Later" (open, 50) | Numbered roadmap 1–6 runs in parallel with D01–D08 and C1–C4; Launch Ready mixes founder actions with merged-but-unverified work | Pick one scheme; move founder-only items under #1073 |
| 34 "D08 · Custom domains" (open, due 23 Dec) | 4 open (#1058, #1059, #1060, #1061); all blocked on founder item 9 | Keep; due date at risk |
| 10 "Phase 0 — Protect the data" (closed) | Its done-criterion (timed restore, rollback rehearsed, test alert) is not met: #46, #45, #606 open | Leave closed; add "superseded by milestone 18 / #1073" to its description |
| 12 "Phase 2 — Prove it with real shops" (closed, 0 issues) | Obligation lives on in #58, #149 | Same annotation, pointing to C1 |
| 13 "Phase 3 — Release gate" (closed) | #145 release gate still open (D06) | Same annotation, pointing to #145 |
| 14 "Mission 200K — Growth" (closed) | 16 Mission 200K issues (#617–#633) open in milestone 19 | Annotate as moved to 19 |
| 15 "Storefront Pickup", 16 "Customers and Sales Pipeline", 8 "Startup Builder", 7 "Team and Control" (closed) | Described as "paused during the eight-week freeze", not done; their work is open in D07 (#527–#533) and milestone 19 (#413, #459, #466, #467, #468, #430) | Annotate as moved; do not reopen |
| No milestone | #1046, #1048, #1049, #1073 | #1049 (flaky test) needs an owner; the order issues can stay unmilestoned |

## 6. Duplicates and contradictions

### 6.1 Duplicate or overlapping open issues

| Group | Overlap | Suggested action |
|---|---|---|
| #58, #149 | Both: 3–5 shop private beta for two weeks (both in C1) | Keep #58 (concrete checklist); close #149 into it |
| #231, #312, #645, #139 | First 100 paying businesses / acquisition engine; #139 is the parent | Keep #139 and one execution issue; close or link the rest |
| #41, #146 | Legal pages vs legal and support signoff (founder checklist treats them together) | Merge into one founder item |
| #47, #145, #117, #151, #871 | Launch rehearsal and four release gates | Make #145 the single gate; others become its checklist |
| #232, #618, #939 | MRR/retention scorecard, cohort scorecard, visit-to-paying funnel | Fold #232 and #618 into one scorecard |
| #464, #696 | Owner command view vs exception-only dashboard (#696 says it extends #464) | Make #464 a slice of #696 |
| #457, #538, #581 | Procurement: PR #1016 served both #538 and #457 | Close #457 when #1016 criteria are verified; keep #538 as the trace |
| #456, #546 | Bank reconciliation vs settlement and bank deposit matching (#851 merged) | Fold #456 remainder into #546 |
| #458, #544 | Stock per location and transfers | Fold #458 into #544 |
| #627, #586 | Migration from spreadsheets vs historical record migration | Link; keep #586 for Books |
| #463, #653 | Business formation/compliance (product) vs Aum compliance execution | Link as product vs automation |
| #865, #731 | About page redesign vs About page copy (#749, #759 merged); #1070 does #865's footer line | Close #865 after #1070 if nothing else is left |
| #893, #894, #977 | Logo/banner on shop addresses, branding survives redeploys, subdomain PR | Keep #893 for the subdomain release; #894 is the public-page check |
| #421, #615, #190 | Meta-epics: MVP inventory, eight-week freeze, production hardening; superseded by #776 and #1073 | Close as superseded, with a pointer |

### 6.2 Obsolete or contradicted by founder decisions

| Issue | Conflict | Suggested action |
|---|---|---|
| #38, #139, #141, #150, #232, #312 | Bodies state Specialist $500/location/week and call the $69 plan "Standard". Authoritative: Free $0, Intelligent $69/month, Specialist $690/week per location (#690; Founder Executive Order 019; #639, #1072) | Edit the price lines; keep history in a note |
| #322 Shopify read-only sync pilot | #1072 records a founder decision: no Shopify integration | Close as not planned |
| #156 SSN key rotation | #42 closed; new collection off; no code reads `SSN_ENCRYPTION_KEY` (#1073) | Replace with the retention decision (founder item 10) |
| #141 (P0 launch-blocker) | Automated Stripe billing is off by founder order | Drop launch-blocker or re-scope (4.2) |
| #615 eight-week freeze to 7 Feb 2027 | Active D-series delivery and Orders 015/016 replaced the freeze plan | Close as superseded |
| #737, #740 corporate information center, investor pages | Order 019: do not present AumKeeper as an incorporated company before verified registration | Founder review before any work |

## 7. Executive order obligations

| Order | Where tracked | Delivered | Still owed |
|---|---|---|---|
| 015 "Zero Backlog" | #776 (no issue) | Trains 1–8 merged; Train 3 held for #46 | A disposition (one of nine) for every open issue. No per-issue register found on #776, `docs/` or any issue; open issues rose from 179 (21:40Z 17 Dec) to 191 |
| 015-A "Institutional Memory" | #1046 | #1051 (Train 8): `docs/README.md` index of 51 docs, `docs/audits/1046-documentation-audit.md` (36 findings) | #1072 (29 of 36, in Train 9); 7 findings wait on founder items; capability register with seven statuses (directive 7, 9); architecture and dependency maps (8); archive of superseded orders (6); handover before Operation Craft (15) |
| 016 "Clean Dawn" | #1048 | Restore workflow #1041; customer-feedback issue form; on `main` since train 9 (#1074): `docs/clean-dawn-handover.md`, `docs/clean-slate.md`, `db/maintenance/clean_slate_inventory.sql`, the `AGENTS.md` session model | Inventory not run on production; removal not rehearsed on a restored copy; restore drill (#46); the founder's removal list. Clean slate waits on founder items 1 and 4 |
| 016-B | #1073, the 4.1 issues | 18 train-closed issues re-checked; 14 reopened with exact remaining checks; one founder list (#1073) | Production checks (4.1); session handover comments on #1046 |
| 018 / 018-A / 018-B (D08) | #1061, milestone 34 | #1053–#1057, #1062, #1066, #1068 merged and in production with `CUSTOM_DOMAINS_ENABLED` off; #1071 merged 05:16Z closed #1069; #1058 re-review of B1 passed | #1058 final sign-off; #1059 staging proof and first real domain; #1060 token and test domain; UNLOCK on #776 |
| 019 | #776 (05:07Z), #1070, #1072 | Authority settled: Claude Pro session holds D08 until done, Fable the rest; one lock on #776 | Merge #1070 (footer) and #1072 (legal placeholders, $690); `main` still says "AumKeeper, Inc." in the footer and "Aumkeeper Inc. of Louisiana" in `docs/legal-review-draft.md` and `docs/commercial-policy-signoff.md` |
| 020 "Aum Memory" (initiated by Duet, an agent; shipped work kept by the founder, 18 Dec 2026) | This reconciliation | $690/week per location in #1070, #1072, #979 and #639 | Fix the 6 issue bodies in 6.2; the milestone and duplicate fixes above |

## Field discovery follow-up, 21 December 2026

[#1186](https://github.com/aumbhinc/aumkeeper/issues/1186) records the founder's 19 December El Greengo field report in San Antonio. A prospect could not open a texted link and was unsure which email to use. The original URL, device and cause remain unknown. This entry supplements the 18 December snapshot above.

| Customer outcome | Evidence and next check |
|---|---|
| Open a public link without switching to desktop | At deployed `dc5e03a`, signed-out HTTPS GETs for `/connect`, `/for/smoke-shops` and `/demo` each returned 200 without redirects. Use the original link privately when available. Check link detection, TLS and every redirect in native and in-app browsers on iOS and Android, desktop and a slow connection. Record only sanitized paths and outcomes. |
| Try a sale without registering (#1175–#1182) | From `/connect`, choose **Try a sample sale**, then **Record sample sale**. Two automated Chromium runs on production with only same-origin GETs allowed reached a $7.00 sample receipt with 10 bottles left. One 360 × 800 emulation took 3.50 seconds and one 1280 × 800 run took 2.71 seconds from navigation. Neither measures human time or SMS delivery. The demo is a generic market. Verify a relevant synthetic example with restricted-product safeguards and measure the 30-second goal with a person. |
| Get help and resume later | Verify a challenged call or text and a desktop fallback under #1184. Check plain-language email guidance, optional enrollment and resume under #1185. Keep real contact details and credentials out of evidence. |

Run `go test -count=1 -run '^TestConnectToSampleReceiptOnPhone$' -v ./cmd/myapp` with Chromium and the disposable test environment. A browser skip leaves the check open. Keep #1186 open until the field checks and remaining linked outcomes are verified.
