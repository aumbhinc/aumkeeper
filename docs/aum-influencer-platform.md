# Aum Influencer platform (AI01)

Founder Executive Orders of 20 Dec 2026 (#1196, #1197). Terminology and what the rename does not change: [aum-influencer.md](aum-influencer.md) (PR #1200). This page records what is built, with evidence, milestone by milestone.

**Rule for every milestone:** influence is earned through contribution, never followers, popularity or paid rankings. The Aum Influencer professional identity is separate from the Specialist commercial plan ($690/week per location), which nothing here touches.

## Milestones

| # | Issue | Milestone | Status |
|---|---|---|---|
| 1 | #1209 | Professional registration, identity and expertise verification | Slice 1 in review (this PR) |
| 2 | #1210 | Profiles, portfolios and capabilities | Planned (after 1) |
| 3 | #1211 | Owner discovery and matching | Planned (after 2) |
| 4 | #1212 | Scoped assignments, permissions and deliverables | Built, not deployed: its migration waits for the restore drill. Limits below |
| 5 | #1213 | Owner-confirmed satisfaction and contribution verification | Built with 4, not deployed. Limits below |
| 6 | #1214 | Aum Impact Score | Formula needs founder approval before build (after 5) |
| 7 | #1215 | Reputation and recognition | Planned (after 6) |
| 8 | #1216 | Earnings and compensation | **Blocked:** separate financial approval |
| 9 | #1217 | Aum AI recommendations and stakeholder connectivity | Planned (with #1197) |

## AI01-1 slice 1: registration and credential verification (#1209)

What a person can do:

- **Register** at `/influencer` once signed in, with or without a business of their own (`handlers.RequireSignedIn`). They give a display name, one classification and an optional summary. The classifications are accountant, developer, consultant, engineer, creator, mentor, connector, legal professional and other.
- **Declare credentials** (licence, certification, degree, membership, other), with issuer, region and an optional expiry, up to `domain.MaxCredentials` (20). They can remove a credential but not edit it, so a verification always refers to what was checked.
- **Withdraw** the registration. It is hidden, not deleted: details, credentials and their verification history are kept. Saving the edit form never re-registers (`repository.UpdateInfluencer` only changes an active registration, and an edit form opened before the withdrawal gets "Nothing was saved"); the person registers again with the separate **Register again** button (`repository.RegisterInfluencer`), which reactivates the same registration with the details they submit. A second registration while already active changes nothing ("You're already registered").
- **Remove** a credential: it is hidden from their page and kept with its verification history. The page says so and gives support@aumkeeper.com for deletion requests.
- The registration POST (`POST /influencer`) is rate-limited per account (30 an hour) and per client IP (120 an hour), in memory, with the shared `RateLimiter` (`api/handlers/ratelimit.go`). The page is behind sign-in (`handlers.RequireSignedIn`), so it is not open to anonymous visitors.

What AumKeeper staff can do (`ADMIN_EMAILS` only; everyone else gets 404):

- At `/admin/influencers`, see every registration and **record a verification outcome**: verified, could not confirm, or withdraw verification, with how it was checked. Rows in `influencer_verifications` are only ever added.

Rules enforced in code:

- The page promises only what exists: AumKeeper may contact a registered person, and nothing is shown to businesses yet (owner discovery is #1211).
- A credential is shown as verified only while its latest recorded outcome is `verified` and it has not expired (`domain.Credential.Status`). Everything a person declares starts as "Unverified (self-declared)".
- Each person reads and writes only their own rows. Removing another person's credential returns 404.
- POSTs must be same-origin. Store PIN sessions get 404.
- No SSN, government ID or licence numbers are collected, and the page tells people not to enter them.
- Nothing is public. There is no directory, no outreach and no email.

Schema: `db/migrations/202612201900_influencers` (tables `influencers`, `influencer_credentials`, `influencer_verifications`).

Tests:
- `internal/domain/influencer_registration_test.go` covers status and validation.
- `api/handlers/influencer_test.go` covers registration, isolation, admin-only verification, kept history, withdrawal and store sessions.

## AI01-4 and AI01-5: assignments and the contribution record (#1212, #1213)

**The owner** (`/assignments`, linked from the team page) names one person by exact email, a title, the work, 1 to 10 deliverables, optional permissions and a last day (at most 30 days, counting today). They cancel or end it in one tap. Once work is delivered they confirm it or dispute it with a reason, and rate satisfaction 1 to 5, once, after it is over. **Admins** see the page and confirm or dispute; creating, ending and rating are the owner's. Members and store PIN sessions can't open it.

**The influencer** (`/influencer/assignments`, with or without a business) sees an invitation while registered, accepts it with the confidentiality terms or declines, records each deliverable with a short note, and can leave at any time.

Rules enforced in code (`internal/aum/assignments.go`, `assignment_ledger.go`):

- **No lookup, so nothing is revealed.** The email is stored, not checked. The owner gets the same answer whether or not anyone is registered with it, and learns more only when that person answers. Someone who registers with that email before the last day sees the invitation then. AumKeeper sends no email.
- **One permission model.** Accepting issues an ordinary row in `aum_access_grants`, in the same transaction, through the checks `GrantAccess` uses (`checkGrant`, `grantTx`). The executor reads only that grant. An assignment with no permissions issues no grant. Only tools marked `Specialists: true` can be named: today `record_sale` and `sale_draft_status`.
- **Ending is immediate.** The owner ending it, the influencer leaving, and withdrawing the registration each revoke the grant in the same transaction. The last day ends it by time. New requests, replays and queued steps are then refused by the existing checks. A tool run already underway finishes, as with any grant.
- **Afterwards the influencer keeps** the title, dates, status and their own notes. Nothing else of the business is loaded for them.
- **The record only grows.** A database trigger refuses `UPDATE` and `DELETE` on `influencer_contributions`, except when the business itself is deleted. A record stops at 200 entries (the influencer's deliveries at 150, so the owner can always answer); ending and rating still work.
- **The owner's page warns when the record does not match** (`VerifyLedger`). Hashes cover the title, work, deliverables, permissions, end time, terms version and every entry's content, author and time. The check also compares who accepted, and when, with the first entry.
- **What the check does not prove.** It does not cover the assignment's status, who created it, the invited email, how it ended or its grant number. The trigger does not stop `TRUNCATE`, or a database administrator who disables it; the check then notices missing or changed entries only while the assignment row still holds the old length and last hash. Someone who can rewrite both tables can recompute everything unnoticed.
- **Facts, not scores:** deliverables agreed, delivered, confirmed and ever disputed, days until all were delivered, and Aum tool runs that succeeded under the assignment's grant. No score, no money.
- **Open assignments always show** on both pages, so they can be ended. Of those that are over, the newest 100 show. A person sees the 5 newest invitations from any one business.
- The data download says "influencer" when a withdrawal ended an assignment, as the page does.
- Someone on the business's team can't take its assignments, and nobody decides on their own work.

Not built:

- **No page or route lets an influencer run a granted tool.** `/assistant/tools` acts only in the signed-in person's own business. The permissions are recorded and enforced, but give nothing to open today; the owner's page says so.
- No reminders, messages or file attachments. After an assignment ends the influencer can't answer a new dispute.

Schema: `db/migrations/202612240330_influencer_assignments`. Both tables are in the business's data download.

**Before rolling the code back** to a release without assignments: that release still honours the grants but has no page to end them, and withdrawing a registration there would not revoke them. Revoke them first, then roll back:

```sql
UPDATE aum_access_grants SET revoked_at = NOW()
WHERE revoked_at IS NULL AND id IN (SELECT grant_id FROM influencer_assignments);
```

The assignments then still read as active if the release returns; their owners end them and create new ones. Keep the tables: the down migration deletes the record.

Tests: `internal/aum/assignments_db_test.go` and `assignments_review_db_test.go`, `api/handlers/assignments_test.go`, `cmd/myapp/influencer_assignment_browser_test.go` (phone), `TestRoleMatrix`.

## Founder decisions

1. **Legal review of the confidentiality terms** (`internal/domain/assignment_terms.go`, version 2026-12-24). They are plain terms, not legal advice, and no lawyer has reviewed them. A changed text needs a new version.
2. **Admins confirming work.** #1213 allows "the owner (or admin)". Admins can confirm and dispute but not rate, create or end. Say if only the owner should decide.
3. **Whether influencers should get a page to run granted tools,** and which. It would be the first time someone outside a business acts inside it.
4. **How long to keep the record.** An influencer can't remove their notes; they go only when the business is deleted.
5. **Verification of credentials.** Verification beyond manual staff review (for example an identity-verification service) would add cost and data handling, so it needs approval first.
