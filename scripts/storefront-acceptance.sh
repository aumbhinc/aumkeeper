#!/usr/bin/env bash
# Customer acceptance check for a live online store (#1198, Operation Jared).
#
#   scripts/storefront-acceptance.sh <origin> <shop-slug> [other-shop-slug]
#
# Checks what a signed-out customer sees, against the code that is actually
# deployed: the store page, its products, product links (when the deploy has
# them), quote request forms (when it has them), whether any item
# can really be ordered, and a store that doesn't exist. With another shop's
# slug it also checks that this store's products are not served under it.
#
# Read-only: GET requests only. It sends no orders, no quote requests and no
# credentials, so it is safe against a real customer's store. Submitting a
# test order or quote request, and hearing the owner's alert, stay manual
# steps (docs/deploy-smoke.md, "Checking a customer's store"), on staging or with the owner's
# approval.
#
# Prints PASS / FAIL / SKIP per check and exits non-zero on any FAIL.
# No pipefail: `curl | grep -q` would report a match as a failure when grep
# stops reading early. Each check tests its own result instead.
set -u

origin="${1:-}"
slug="${2:-}"
other="${3:-}"
if [ -z "$origin" ] || [ -z "$slug" ]; then
  echo "usage: $0 <origin> <shop-slug> [other-shop-slug]" >&2
  exit 2
fi
origin="${origin%/}"
fails=0
pass() { echo "PASS  $*"; }
fail() { echo "FAIL  $*"; fails=$((fails + 1)); }
skip() { echo "SKIP  $*"; }
code() { curl -s -o /dev/null -w '%{http_code}' --max-time 20 "$@"; }

store="$origin/shop/$slug"
page=$(mktemp)
trap 'rm -f "$page" "$page.h"' EXIT

# 1. The store page loads for a signed-out visitor and is not cached.
status=$(curl -s -D "$page.h" -o "$page" -w '%{http_code}' --max-time 20 "$store")
if [ "$status" = 200 ]; then
  pass "store page $store returns 200"
else
  fail "store page $store returns $status (store missing, private, or down)"
  echo "RESULT: $fails failure(s)"
  exit 1
fi
grep -qi '^cache-control:.*no-store' "$page.h" && pass "store page is not cached" || fail "store page has no Cache-Control: no-store"

# 2. Customers can see at least one product.
products=$(grep -o "/shop/$slug/p/[0-9]*" "$page" | sort -u)
asks=$(grep -o "/shop/$slug/ask?product=[0-9]*" "$page" | sort -u)
# A quantity box appears only for items that can really be ordered now.
carts=$(grep -c 'name="qty_' "$page" || true)
if [ -n "$products$asks" ] || grep -q 'commerce-price' "$page"; then
  pass "store page shows products"
else
  fail "store page shows no products (nothing published, or all hidden)"
fi

# 3. Each product link opens (deploys with product links, #1207).
if [ -z "$products" ]; then
  skip "no product links on the page (feature not deployed, or no products)"
else
  for p in $products; do
    c=$(code "$origin$p")
    [ "$c" = 200 ] && pass "product link $p returns 200" || fail "product link $p returns $c"
  done
fi

# 4. Each quote request form opens and can be sent (deploys with #1202).
if [ -z "$asks" ]; then
  skip "no Request a quote links (no quote items, or feature not deployed)"
else
  for a in $asks; do
    form=$(curl -s --max-time 20 "$origin$a")
    if echo "$form" | grep -q "action=\"/shop/$slug/ask\"" && echo "$form" | grep -q 'name="ticket"'; then
      pass "quote form $a opens with a signed ticket"
    elif echo "$form" | grep -q "Quote requests aren"; then
      fail "quote form $a says requests aren't open (STOREFRONT_ORDERS_ENABLED or signing key)"
    elif echo "$form" | grep -q "taking requests"; then
      fail "quote form $a says this item isn't taking requests"
    else
      fail "quote form $a did not render a form"
    fi
  done
fi

# 5. Ordering: report what a customer can actually do.
if [ "$carts" -gt 0 ]; then
  pass "$carts item(s) can be ordered now"
else
  skip "no cart on the page: browsing and quotes only (expected without a pickup address and prices)"
fi

# 6. A made-up store is a 404, never another store's page.
missing="$slug-does-not-exist-$RANDOM"
c=$(code "$origin/shop/$missing")
[ "$c" = 404 ] && pass "unknown store returns 404" || fail "unknown store /shop/$missing returns $c"

# 7. Tenant isolation: this store's products are not served under another shop.
if [ -z "$other" ]; then
  skip "no other shop given, isolation check not run"
elif [ "$other" = "$slug" ]; then
  fail "the other shop must be a different store than $slug"
elif [ "$(code "$origin/shop/$other")" != 200 ]; then
  # A missing or private shop answers 404 to everything, which proves nothing.
  fail "other shop $other is not a live store, so isolation can't be tested"
elif [ -z "$products$asks" ]; then
  skip "no product ids to test isolation with"
else
  # Only a 404 proves isolation: a timeout (000) or a 5xx proves nothing.
  for id in $(printf '%s\n' $products $asks | grep -oE '[0-9]+$' | sort -u); do
    c=$(code "$origin/shop/$other/p/$id")
    [ "$c" = 404 ] && pass "product $id not served under $other (/p/$id returns 404)" || fail "product $id under $other: /p/$id returns $c, want 404"
    c=$(code "$origin/shop/$other/ask?product=$id")
    [ "$c" = 404 ] && pass "no quote form for product $id under $other (404)" || fail "quote form for product $id under $other returns $c, want 404"
  done
fi

echo "RESULT: $fails failure(s)"
[ "$fails" = 0 ]
