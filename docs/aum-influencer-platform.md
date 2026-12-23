# Aum Influencer platform (AI01)

Founder Executive Orders of 20 Dec 2026 (#1196, #1197). Terminology and what the rename does not change: [aum-influencer.md](aum-influencer.md) (PR #1200). This page records what is built, with evidence, milestone by milestone.

**Rule for every milestone:** influence is earned through contribution, never followers, popularity or paid rankings. The Aum Influencer professional identity is separate from the Specialist commercial plan ($690/week per location), which nothing here touches.

## Milestones

| # | Issue | Milestone | Status |
|---|---|---|---|
| 1 | #1209 | Professional registration, identity and expertise verification | Slice 1 in review (this PR) |
| 2 | #1210 | Profiles, portfolios and capabilities | Planned (after 1) |
| 3 | #1211 | Owner discovery and matching | Planned (after 2) |
| 4 | #1212 | Scoped assignments, permissions and deliverables | Planned (reuses `aum_access_grants`) |
| 5 | #1213 | Owner-confirmed satisfaction and contribution verification | Planned (after 4) |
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

**Open founder decision:** verification beyond manual staff review (for example an identity-verification service) would add cost and data handling, so it needs approval first.
