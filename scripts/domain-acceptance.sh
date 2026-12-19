#!/usr/bin/env bash
# Custom domain acceptance checks (#1059, docs/custom-domains.md).
#
#   scripts/domain-acceptance.sh live <hostname> <shop-slug> [app-host]
#       The domain is connected: DNS, HTTPS, the shop's pages, isolation and
#       header checks, and production untouched.
#   scripts/domain-acceptance.sh gone <hostname> [app-host]
#       The domain was removed, lost its proof or its plan lapsed: it must
#       no longer serve a shop.
#
# app-host defaults to aumkeeper-staging.fly.dev. Needs curl and openssl;
# dig is used when installed. Prints PASS/FAIL per check and exits non-zero
# on any failure. Sends no credentials and changes nothing.
set -uo pipefail

mode="${1:-}"
fails=0
pass() { echo "PASS  $*"; }
fail() { echo "FAIL  $*"; fails=$((fails + 1)); }
code() { curl -s -o /dev/null -w '%{http_code}' --max-time 20 "$@"; }
body() { curl -s --max-time 20 "$@"; }

dns() { # name type
  if command -v dig >/dev/null; then
    dig +short "$1" "$2"
  else
    curl -s --max-time 10 "https://dns.google/resolve?name=$1&type=$2" |
      grep -o '"data":"[^"]*"' | cut -d'"' -f4
  fi
}

prod_untouched() {
  [ "$(body https://aumkeeper.com/readyz)" = "ok" ] && pass "production /readyz is ok" || fail "production /readyz is not ok"
  # Production reserves its own subdomains: a request naming the test host
  # at production gets the app, never a shop.
  b=$(body -H "Host: $1" https://aumkeeper.com/ || true)
  if echo "$b" | grep -q '/shop/[a-z0-9-]*/cart'; then
    fail "production served a shop for Host: $1"
  else
    pass "production does not serve a shop for $1"
  fi
}

case "$mode" in
live)
  host="${2:?hostname}"
  slug="${3:?shop slug}"
  app="${4:-aumkeeper-staging.fly.dev}"

  # Either a CNAME to the app, or A/AAAA records equal to the app's own.
  cname=$(dns "$host" CNAME | tail -1)
  if [ "${cname%.}" = "$app" ]; then
    pass "CNAME $host -> $app"
  elif [ -n "$(dns "$host" A)" ] && [ "$(dns "$host" A | sort)" = "$(dns "$app" A | sort)" ] &&
       [ "$(dns "$host" AAAA | sort)" = "$(dns "$app" AAAA | sort)" ]; then
    pass "A/AAAA for $host match $app"
  else
    fail "$host points neither by CNAME nor by A/AAAA at $app (and Cloudflare must be 'DNS only')"
  fi
  dns "_aumkeeper.$host" TXT | grep -q . && pass "TXT _aumkeeper.$host present" || fail "TXT _aumkeeper.$host missing"

  c=$(code "https://$host/")
  [ "$c" = "200" ] && pass "https://$host/ answers 200 with a trusted certificate" || fail "https://$host/ answered $c"
  cert=$(echo | openssl s_client -connect "$host:443" -servername "$host" 2>/dev/null | openssl x509 -noout -subject -issuer -enddate 2>/dev/null)
  echo "      certificate: $(echo "$cert" | tr '\n' ' ')"
  echo "$cert" | grep -qi "$host" && pass "certificate names $host" || fail "certificate does not name $host"

  for p in "/shop/$slug/cart" "/shop/$slug/cart/checkout"; do
    c=$(code "https://$host$p")
    [ "$c" = "200" ] && pass "$p answers 200 on $host" || fail "$p answered $c on $host"
  done
  # Only this shop's pages: other shops and app pages are not served here.
  for p in "/shop/zz-not-this-shop" "/shop/zz-not-this-shop/cart" "/dashboard" "/admin" "/login"; do
    c=$(code "https://$host$p")
    [ "$c" = "404" ] && pass "$p is 404 on $host" || fail "$p answered $c on $host (want 404)"
  done
  # X-Forwarded-Host never selects a shop.
  b=$(body -H "X-Forwarded-Host: $host" "https://$app/")
  if echo "$b" | grep -q "/shop/$slug/cart"; then
    fail "X-Forwarded-Host: $host on $app served the shop"
  else
    pass "X-Forwarded-Host is ignored"
  fi
  # An unknown host that reaches the app is not served a shop.
  c=$(code --resolve "zz-unknown-host.example.com:443:$(dns "$app" A | tail -1)" -k "https://zz-unknown-host.example.com/")
  [ "$c" != "200" ] && pass "unknown host is not served ($c)" || fail "unknown host answered 200"
  prod_untouched "$host"
  ;;
gone)
  host="${2:?hostname}"
  c=$(code "https://$host/")
  [ "$c" != "200" ] && pass "https://$host/ no longer serves a shop ($c)" || fail "https://$host/ still answers 200"
  prod_untouched "$host"
  ;;
*)
  sed -n '2,13p' "$0"
  exit 2
  ;;
esac

echo
[ "$fails" -eq 0 ] && echo "All checks passed." || echo "$fails check(s) failed."
exit "$fails"
