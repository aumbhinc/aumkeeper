# Custom domains runbook

Epic #1061, this part #1059. Lets a shop owner serve their storefront at their own domain (for example `shop.example.com`) instead of the AumKeeper link. Certificates come from Fly.io. The contract is `internal/customdomain/customdomain.go`.

## Status lifecycle

| Status | Meaning | Next |
|---|---|---|
| `pending` | Waiting for the owner's DNS records (TXT proof, CNAME or A/AAAA). Several shops may be pending on one hostname; a pending claim never blocks anyone. | Checked about every minute. When proof is seen the domain is claimed (`verified`) before any certificate is requested. Proven first by another shop, or no proof within 72 hours: `failed`. |
| `verified` | TXT proof seen; the shop holds the hostname and a Fly certificate has been requested. | `active` when Fly reports it issued; `failed` (certificate deleted) if not issued within 72 hours of the add. |
| `active` | Certificate issued; the domain serves the shop. Re-checked about hourly. | `removed` if proof is lost. |
| `failed` | Gave up; `LastError` says why. Holds nothing: the hostname and the shop's one-domain slot are free. | Owner fixes DNS and adds again. |
| `removed` | Removed by the owner, by lost proof or by a lapsed plan. Certificate deleted. | The hostname can be added again by anyone. |

Any live domain (`pending`, `verified`, `active`) is set to `removed` and its certificate deleted when the shop's plan no longer includes a custom domain. Serving checks the plan on every lookup (cached up to 30 seconds), so a lapsed plan stops serving within 30 seconds; the checker disconnects it within the hour. After renewing, the owner adds the domain again; the TXT record is still in place, so it reconnects within minutes.

Only `active` domains route. Unknown or non-active hosts return 404. `X-Forwarded-Host` never selects a shop.

## Security model

- **Ownership:** a hostname is held only after its TXT proof is seen. The database lets one shop hold a proven hostname (`storefront_domains_hostname_proven`), so the first shop to prove it wins and a claim by someone who does not control the DNS can never block the real owner (#1069).
- **One domain per shop:** enforced by the database (`storefront_domains_one_per_workspace`), so concurrent adds cannot exceed it. `failed` and `removed` don't count.
- **Certificates:** requested only after the hostname is claimed; deleted when the owner removes the domain, when proof is lost, when the plan lapses, or when issuance times out.
- **Routing:** only the `Host` header picks the shop; `X-Forwarded-Host` is ignored; only the shop's own pages are served; unknown, inactive or unentitled hosts return 404, and a failed lookup returns 503, never the app.
- **Plans:** checked on the server for adding a domain and for serving it. Removing is always allowed, so an owner whose plan lapsed can still disconnect.
- **Credentials:** `FLY_API_TOKEN` is read only from the Fly secret, never logged, rendered or included in errors.
- Review: #1058. Tests: `internal/customdomain/verify`, `internal/repository/storefront_domains_integration_test.go` (including concurrent adds and proofs), `api/handlers/domain_settings_test.go`, `cmd/myapp/custom_domains_test.go`, `cmd/myapp/storefront_custom_hosts_test.go`.

## Plans

- Free: AumKeeper link only, no custom domain.
- Intelligent ($69/month): one custom domain per storefront.
- Specialist ($690/week per location): a custom domain plus managed setup help from us.
- Buying and renewing the domain is the customer's cost, paid to their registrar.
- SSL and connectivity are included in paid plans, subject to the costs below.

## Owner steps (GoDaddy and Namecheap)

In AumKeeper: Settings, Custom domain, enter the hostname. The page shows the exact values to copy. Then, at the registrar's DNS page for the domain:

1. TXT record: host `_aumkeeper.<host>` (for `www.example.com` use `_aumkeeper.www`; for the apex `example.com` use `_aumkeeper`), value is the token shown by AumKeeper.
2. For `www` or any subdomain: CNAME, host `www` (or the subdomain), value is the Fly app hostname (`CUSTOM_DOMAIN_CNAME_TARGET`).
3. For the apex (`example.com`): A record to `CUSTOM_DOMAIN_IPV4` and AAAA record to `CUSTOM_DOMAIN_IPV6`. GoDaddy cannot put a CNAME on the apex, so use A/AAAA there. Namecheap can also use A/AAAA (or its ALIAS record).
4. Remove any existing A/AAAA/CNAME for the same host first; a host cannot have a CNAME alongside other records.
5. Wait. DNS can take minutes to hours. AumKeeper rechecks about every minute while pending.

GoDaddy: My Products, the domain, DNS, Add New Record. Namecheap: Domain List, Manage, Advanced DNS, Add New Record. Both append the domain name to the host automatically; enter only the part before it.

## Environment variables

| Name | Purpose |
|---|---|
| `CUSTOM_DOMAINS_ENABLED` | Master flag. Off: custom hosts return 404 and the settings page is hidden. |
| `FLY_API_TOKEN` | Fly secret (`fly secrets set`), used to manage certificates. Never in Git or logs. |
| `CUSTOM_DOMAIN_CNAME_TARGET` | Fly app hostname owners CNAME to. |
| `CUSTOM_DOMAIN_IPV4` | Fly IPv4 owners point apex A records to. |
| `CUSTOM_DOMAIN_IPV6` | Fly IPv6 for apex AAAA records. |

## Costs (Fly.io, last checked 17 Dec 2026)

Sources: https://docs.fly.io/about/pricing (fly.io/docs/about/pricing redirects there) and https://docs.fly.io/networking/custom-domain. The fetch tool returned stored copies dated 27 Oct 2026 (pricing) and 27 Oct 2026 (custom domain page). Recheck the live page before enabling in production.

- Single-hostname certificate: $0.10/month each. The first 10 single-hostname certificates per organization are free.
- Wildcard certificate: $1/month each. Not used by this feature.
- Dedicated IPv4: $2/month (optional).
- Shared IPv4: no charge, one per app. IPv6: no charge.
- Apex on shared IPv4: Fly's custom-domain page recommends A and AAAA for the apex and says the values appear in the dashboard or `fly certs add` output; it does not discuss shared versus dedicated. A Fly community thread (https://community.fly.io/t/dns-setup-can-i-add-a-record-for-ipv4-if-it-is-public-shared/19040) says an A record to the app's shared IPv4 works alongside AAAA. Not officially documented for apex; prove it on staging (below) before promising apex support.
- Rechecked 17 Dec 2026 (late evening CST): the fetch tool again returned the 27 Oct 2026 copies; no live confirmation was possible from the engineering session. Figures unchanged.
- Issuance needs AAAA: Fly issues and renews only when the host has an AAAA record to the app (a CNAME to the Fly app hostname provides it), an `_acme-challenge` CNAME, or a `_fly-ownership` TXT record. Apex owners must add **both** A and AAAA; an A record alone will stay `verified` until the 72-hour timeout.
- Let's Encrypt limits (per the Fly page): 50 certificates per registered domain per week, 5 duplicates per week, 5 failed validations per hostname per hour. These apply per customer domain, not to AumKeeper as a whole; requesting a certificate only after proof keeps failed validations rare.
- No per-app or per-organization certificate cap is documented. Ask Fly support before planning beyond about 10,000 domains on one app.

Monthly certificate cost, one certificate per shop (the plan allows one hostname; the other form is forwarded at the registrar):

| Connected domains | Fly certificates per month |
|---|---|
| 100 | $9 |
| 1,000 | $99 |
| 10,000 | $999 |
| 200,000 | $19,999 |

That is about $0.10 per paying shop per month against $69 (Intelligent) or $690 per week (Specialist). No dedicated IPv4 is needed. Domain registration and renewal are paid by the customer.

## Staging proof checklist

Use an already-authorized domain on staging (`APP_ENV=staging`, docs/staging.md). Tick each with evidence in the PR or #776.

- [ ] Apex and `www` both added, TXT verified, status reaches `active`.
- [ ] Both serve the shop over HTTPS with a valid certificate (apex uses A/AAAA on the shared IPv4).
- [ ] Browse, cart and checkout work on the custom host.
- [ ] Remove the domain: it returns 404 and status is `removed`.
- [ ] Re-add the same domain to the same workspace: reaches `active` again.
- [ ] Takeover attempt: while the first workspace holds the hostname, a second workspace's add is refused (`ErrTaken`); before it is proven, a second workspace's pending claim cannot be proven without the TXT value. A request with a forged `X-Forwarded-Host` is not routed.
- [ ] Plan lapse: switch the staging test workspace to Free; the domain returns 404 within 30 seconds and is `removed` with its certificate deleted within the hour; the owner can still open the page and see it.
- [ ] Unknown host returns 404.
- [ ] No token or secret appears in logs.

## Founder setup (one time)

Run these yourself in a terminal with `flyctl` signed in to the AumKeeper organization. Never paste a token into chat, an issue, a commit or a document.

**Staging first** (app `aumkeeper-staging` in `sjc`; deploy it by hand with `Staging deploy (manual)`, which does not need `STAGING_ENABLED`; see docs/staging.md):

1. Create an app-scoped token: `fly tokens create deploy -a aumkeeper-staging -x 720h`. It can manage only that app and expires after 30 days.
2. Store it as the app's secret, straight from the command, without copying it anywhere else:
   `fly secrets set -a aumkeeper-staging FLY_API_TOKEN="$(fly tokens create deploy -a aumkeeper-staging -x 720h)"`
   (one command replaces steps 1 and 2).
3. Read the app's addresses: `fly ips list -a aumkeeper-staging`. Note the shared IPv4 (marked `shared`) and the IPv6.
4. Set the targets: `fly secrets set -a aumkeeper-staging CUSTOM_DOMAIN_CNAME_TARGET=aumkeeper-staging.fly.dev CUSTOM_DOMAIN_IPV4=<shared v4> CUSTOM_DOMAIN_IPV6=<v6> CUSTOM_DOMAINS_ENABLED=true`. (These four aren't secret, but setting them as secrets keeps production's fly.toml unchanged.)
5. Test domain: use a domain the business already owns. Pick a subdomain nobody uses, so production DNS is untouched. The staging test host is `domain-test.aumkeeper.com` (founder order, 19 Dec 2026), with A/AAAA records to staging's addresses. Check it with `scripts/domain-acceptance.sh live domain-test.aumkeeper.com <shop-slug>`. Give it to the engineering session; the owner-side DNS records come from the staging "Your domain" page.
6. Tell the engineering session "staging is configured"; it then runs the staging proof checklist above and posts evidence on #776.

**Production**, only after the staging proof passes: repeat steps 2–4 with `-a aumkeeper-icy-smoke-5765` and `CUSTOM_DOMAIN_CNAME_TARGET=aumkeeper-icy-smoke-5765.fly.dev`, leaving `CUSTOM_DOMAINS_ENABLED` for the last step below.

If a certificate call fails with a permission error during the staging proof, the deploy token doesn't cover certificates; tell the engineering session rather than switching to a broader organization token.

## Enabling in production

1. Staging checklist complete, and the Fly pricing above rechecked.
2. Founder setup above done for production (`FLY_API_TOKEN` and the three targets).
3. Issue #1069 closed and #1058 signed off.
4. Set `CUSTOM_DOMAINS_ENABLED=true` and deploy.
5. Run the smoke check (#613, docs/deploy-smoke.md). Connect one internal test domain end to end.
6. Log the change, smoke result and first domain on #776.

## Rollback

1. Set `CUSTOM_DOMAINS_ENABLED=false` and deploy. Custom hosts return 404; AumKeeper links are unaffected. Domain rows are kept.
2. Optional: `fly certs remove <hostname>` for specific hostnames to stop certificate billing. Do not delete rows from the database.

## Support FAQ

- Stuck on `pending`: the TXT record is missing or wrong. Check the host (`_aumkeeper.www`, not `_aumkeeper.www.example.com` typed twice) and value.
- `verified` but never `active`: DNS for the host does not yet point at Fly, or Fly is still issuing. Check CNAME or A/AAAA.
- GoDaddy will not save a CNAME on `example.com`: use A and AAAA at the apex, or serve the shop at `www`.
- Hostname refused as taken: another shop has proven it. It frees up when that shop removes it, its proof is lost or its plan lapses. If the owner says the domain is theirs, they remove the other shop's TXT record at their registrar; the other shop is then disconnected within the hour.
- Hostname refused as reserved: it belongs to AumKeeper.
- Browser shows certificate warning: wait for `active`; do not send customers earlier.
- Downgrading the plan: the domain stops serving within 30 seconds and is disconnected (certificate deleted) within the hour; the shop link keeps working. After upgrading again, the owner adds the domain again.
- Specialist managed setup: staff ask the owner for registrar access via the registrar's delegated access, never for their password.
