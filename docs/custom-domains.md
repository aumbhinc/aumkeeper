# Custom domains runbook

Epic #1061, this part #1059. Lets a shop owner serve their storefront at their own domain (for example `shop.example.com`) instead of the AumKeeper link. Certificates come from Fly.io. The contract is `internal/customdomain/customdomain.go`.

## Status lifecycle

| Status | Meaning | Next |
|---|---|---|
| `pending` | Waiting for the owner's DNS records (TXT proof, CNAME or A/AAAA). | `verified` when the TXT proof is seen; checked about every minute. |
| `verified` | TXT proof seen; a Fly certificate has been requested. | `active` when Fly reports the certificate issued. |
| `active` | Certificate issued; the domain serves the shop. Re-checked about daily. | `removed` if proof is lost. |
| `failed` | Gave up; `LastError` says why. | Owner fixes DNS and re-adds, or removes. |
| `removed` | Owner removed it, or proof was lost. | The hostname can be added again (by anyone) because only non-removed rows block it (`ErrTaken`). |

Only `active` domains route. Unknown or non-active hosts return 404. `X-Forwarded-Host` never selects a shop.

## Plans

- Free: AumKeeper link only, no custom domain.
- Intelligent ($69/month): one custom domain per storefront.
- Specialist ($690/week): a custom domain plus managed setup help from us.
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

## Costs (Fly.io, checked 17 Dec 2026)

Sources: https://docs.fly.io/about/pricing (fly.io/docs/about/pricing redirects there) and https://docs.fly.io/networking/custom-domain. The fetch tool returned stored copies dated 27 Oct 2026 (pricing) and 27 Oct 2026 (custom domain page). Recheck the live page before enabling in production.

- Single-hostname certificate: $0.10/month each. The first 10 single-hostname certificates per organization are free.
- Wildcard certificate: $1/month each. Not used by this feature.
- Dedicated IPv4: $2/month (optional).
- Shared IPv4: no charge, one per app. IPv6: no charge.
- Apex on shared IPv4: Fly's custom-domain page recommends A and AAAA for the apex and says the values appear in the dashboard or `fly certs add` output; it does not discuss shared versus dedicated. A Fly community thread (https://community.fly.io/t/dns-setup-can-i-add-a-record-for-ipv4-if-it-is-public-shared/19040) says an A record to the app's shared IPv4 works alongside AAAA. Not officially documented for apex; prove it on staging (below) before promising apex support.
- Rough exposure: apex plus www is 2 certificates per customer. Beyond 10 total it is about $0.10 per certificate per month, small next to a $69 plan.

## Staging proof checklist

Use an already-authorized domain on staging (`APP_ENV=staging`, docs/staging.md). Tick each with evidence in the PR or #776.

- [ ] Apex and `www` both added, TXT verified, status reaches `active`.
- [ ] Both serve the shop over HTTPS with a valid certificate (apex uses A/AAAA on the shared IPv4).
- [ ] Browse, cart and checkout work on the custom host.
- [ ] Remove the domain: it returns 404 and status is `removed`.
- [ ] Re-add the same domain to the same workspace: reaches `active` again.
- [ ] Takeover attempt: a second workspace adds the same hostname and is refused (`ErrTaken`) while the first holds it; a request with a forged `X-Forwarded-Host` is not routed.
- [ ] Unknown host returns 404.
- [ ] No token or secret appears in logs.

## Enabling in production

1. Staging checklist complete, and the Fly pricing above rechecked.
2. `fly secrets set FLY_API_TOKEN=...` (deploy-scoped token, never pasted in chat or Git).
3. Set `CUSTOM_DOMAIN_CNAME_TARGET`, `CUSTOM_DOMAIN_IPV4`, `CUSTOM_DOMAIN_IPV6`.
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
- Hostname refused as taken: another shop holds it. It frees up when that shop removes it.
- Hostname refused as reserved: it belongs to AumKeeper.
- Browser shows certificate warning: wait for `active`; do not send customers earlier.
- Downgrading the plan: custom domain stops being allowed under the Free plan; do not delete customer data.
- Specialist managed setup: staff ask the owner for registrar access via the registrar's delegated access, never for their password.
