#!/usr/bin/env bash
# AumKeeper staging setup (docs/staging.md, #612) plus custom domains (#1059).
#
# Run once from anywhere, on a computer where `fly` (flyctl) and `gh` are
# signed in to the AumKeeper accounts. It never prints or stores a token:
# each token goes straight from `fly tokens create` into the secret store.
# Safe to run again; finished steps are skipped. Touches staging only.
#
# Expected cost (Fly price list, checked 17 Dec 2026): app machine
# shared-cpu-1x 1 GB always on about $6.70/month, single-node Postgres
# shared-cpu-1x 256 MB about $2.19/month plus a 1 GB volume $0.15/month,
# shared IPv4 and IPv6 free, one certificate inside the free 10.
# About $9/month in total, within the $30/month budget.
set -euo pipefail

APP=aumkeeper-staging
DB=aumkeeper-staging-db
ORG="${FLY_ORG:-personal}"
REGION="${FLY_REGION:-dfw}"
REPO=aumbhinc/aumkeeper

for tool in fly gh; do
  command -v "$tool" >/dev/null || { echo "Install and sign in to $tool first."; exit 1; }
done
fly auth whoami >/dev/null
gh auth status >/dev/null

read -rp "Email address allowed to receive staging email (yours): " MAIL_ALLOW
[[ "$MAIL_ALLOW" == *@* ]] || { echo "That doesn't look like an email address."; exit 1; }

exists() { fly status -a "$1" >/dev/null 2>&1; }

echo "== 1. Staging app"
exists "$APP" || fly apps create "$APP" --org "$ORG"

echo "== 2. Staging database (single node, its own; never production's)"
if ! exists "$DB"; then
  fly postgres create --name "$DB" --org "$ORG" --region "$REGION" \
    --initial-cluster-size 1 --vm-size shared-cpu-1x --volume-size 1
fi
if ! fly secrets list -a "$APP" | grep -q '^DATABASE_URL'; then
  fly postgres attach "$DB" -a "$APP"
fi

echo "== 3. Addresses (shared IPv4 and IPv6 are free)"
fly ips list -a "$APP" | grep -q 'v6' || fly ips allocate-v6 -a "$APP"
fly ips list -a "$APP" | grep -qi 'shared' || fly ips allocate-v4 --shared -a "$APP"
fly ips list -a "$APP"
read -rp "Paste the shared IPv4 address shown above: " V4
read -rp "Paste the IPv6 address shown above: " V6

echo "== 4. Staging secrets (applied on the first deploy)"
fly secrets set -a "$APP" --stage \
  FLY_API_TOKEN="$(fly tokens create deploy -a "$APP" -x 8760h)" \
  CUSTOM_DOMAINS_ENABLED=true \
  CUSTOM_DOMAIN_CNAME_TARGET="$APP.fly.dev" \
  CUSTOM_DOMAIN_IPV4="$V4" \
  CUSTOM_DOMAIN_IPV6="$V6" \
  STAGING_MAIL_ALLOW="$MAIL_ALLOW" >/dev/null
echo "Secrets set (values not shown):"
fly secrets list -a "$APP"

echo "== 5. GitHub: deploy token and staging switch"
gh secret set STAGING_FLY_API_TOKEN -R "$REPO" --body "$(fly tokens create deploy -a "$APP")"
gh variable set STAGING_ENABLED -R "$REPO" --body true

echo "== 6. First staging deploy"
gh workflow run staging.yml -R "$REPO" -f drill=false
echo "Started. Watch it with: gh run watch -R $REPO"
echo
echo "Check the database before going on. DATABASE_URL must name $DB, never aumkeeper-db:"
echo "  fly ssh console -a $APP -C 'printenv DATABASE_URL' | sed 's#//[^@]*@#//***@#'"
echo
echo "Done. When https://$APP.fly.dev/readyz shows ok, sign up the test shop (see #1059)."
