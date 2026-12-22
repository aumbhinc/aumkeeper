#!/usr/bin/env bash
# AumKeeper staging setup (docs/staging.md, #612) plus custom domains (#1059).
#
# Run on a computer where `fly` (flyctl) and `gh` are signed in to the
# AumKeeper accounts. Safe to run again: every step checks first and skips
# what is already there, so the existing app and database are kept. It never
# prints a token: each one goes straight from `fly tokens create` into a
# secret store, and `gh` reads it from standard input.
#
# Touches staging only. It does NOT set STAGING_ENABLED: automatic promotion
# stays off until the first manual deploy and rollback drill pass and the
# founder approves (docs/staging.md, step 8).
#
# Staging and its database live in sjc (San Jose); production stays in dfw.
# Expected cost (Fly price list, checked 17 Dec 2026): about $9/month.
set -euo pipefail

APP=aumkeeper-staging
DB=aumkeeper-staging-db
ORG="${FLY_ORG:-personal}"
REGION="${FLY_REGION:-sjc}"
REPO=aumbhinc/aumkeeper
# The app's own Fly token (certificates for custom domains) is scoped to the
# staging app and expires after 30 days; rerun this script to replace it.
APP_TOKEN_TTL="${APP_TOKEN_TTL:-720h}"

for tool in fly gh openssl; do
  command -v "$tool" >/dev/null || { echo "Install $tool first."; exit 1; }
done
fly auth whoami >/dev/null
gh auth status >/dev/null

exists() { fly status -a "$1" >/dev/null 2>&1; }
has_secret() { fly secrets list -a "$APP" 2>/dev/null | awk '{print $1}' | grep -qx "$1"; }

echo "== 1. Staging app ($APP)"
if exists "$APP"; then echo "kept"; else fly apps create "$APP" --org "$ORG"; fi

echo "== 2. Staging database ($DB, $REGION, single node; never production's)"
if exists "$DB"; then
  echo "kept"
else
  fly postgres create --name "$DB" --org "$ORG" --region "$REGION" \
    --initial-cluster-size 1 --vm-size shared-cpu-1x --volume-size 1
fi
if has_secret DATABASE_URL; then
  echo "DATABASE_URL already set; kept"
else
  fly postgres attach "$DB" -a "$APP"
fi

echo "== 3. Addresses (shared IPv4 and IPv6 are free)"
fly ips list -a "$APP" | grep -q 'v6' || fly ips allocate-v6 -a "$APP"
fly ips list -a "$APP" | grep -qi 'shared' || fly ips allocate-v4 --shared -a "$APP"
fly ips list -a "$APP"

echo "== 4. Staging secrets (only missing ones are added; applied on the next deploy)"
args=()
if ! has_secret STAGING_MAIL_ALLOW; then
  read -rp "Email address allowed to receive staging email (yours): " MAIL_ALLOW
  [[ "$MAIL_ALLOW" == *@* ]] || { echo "That doesn't look like an email address."; exit 1; }
  args+=("STAGING_MAIL_ALLOW=$MAIL_ALLOW")
fi
if ! has_secret CUSTOM_DOMAIN_IPV4 || ! has_secret CUSTOM_DOMAIN_IPV6; then
  read -rp "Paste the shared IPv4 address shown above: " V4
  read -rp "Paste the IPv6 address shown above: " V6
  args+=("CUSTOM_DOMAIN_IPV4=$V4" "CUSTOM_DOMAIN_IPV6=$V6")
fi
has_secret CUSTOM_DOMAIN_CNAME_TARGET || args+=("CUSTOM_DOMAIN_CNAME_TARGET=$APP.fly.dev")
has_secret CUSTOM_DOMAINS_ENABLED || args+=("CUSTOM_DOMAINS_ENABLED=true")
# Staging can take a test order: its own signing key, never production's.
has_secret STOREFRONT_ORDERS_ENABLED || args+=("STOREFRONT_ORDERS_ENABLED=true")
has_secret CHECKOUT_SIGNING_KEY || args+=("CHECKOUT_SIGNING_KEY=$(openssl rand -hex 32)")
has_secret FLY_API_TOKEN || args+=("FLY_API_TOKEN=$(fly tokens create deploy -a "$APP" -x "$APP_TOKEN_TTL")")
if [ "${#args[@]}" -gt 0 ]; then
  fly secrets set -a "$APP" --stage "${args[@]}" >/dev/null
fi
unset args
echo "Secret names (values not shown):"
fly secrets list -a "$APP"

echo "== 5. GitHub deploy token for staging only"
if gh secret list -R "$REPO" | awk '{print $1}' | grep -qx STAGING_FLY_API_TOKEN; then
  echo "STAGING_FLY_API_TOKEN already set; kept"
else
  fly tokens create deploy -a "$APP" -x "$APP_TOKEN_TTL" | gh secret set STAGING_FLY_API_TOKEN -R "$REPO"
fi

cat <<NEXT

Done. Nothing was deployed and automatic promotion is still off.
Next (docs/staging.md):
  gh workflow run staging.yml -R $REPO -f drill=false
  curl -s https://$APP.fly.dev/readyz      # ok means the database guard passed
NEXT
