# Storefront customer acceptance

Tracking: #1198 (Operation Jared Rescue), #1192. Use it before telling an owner or the founder that a store is live.

A store counts as **delivered** only when every step below passes against the deployed production code (or staging, for the steps that submit anything). Merged or deployed alone is not delivered.

## 1. Automatic, read-only (any store, any time)

```sh
scripts/storefront-acceptance.sh https://aumkeeper.com <shop-slug> [another-shop-slug]
```

It checks, signed out:
- the store page and that it isn't cached;
- that products are visible, and that product links open (once deployed);
- that quote request forms open with a signed ticket (once deployed);
- whether anything can be ordered;
- that an unknown store returns 404;
- with a second shop, that this store's products are not served under it.

It sends only GET requests, so it is safe on a real customer's store. Run it from a machine that can reach the site. A SKIP is a feature that isn't deployed or doesn't apply, not a pass.

## 2. Manual, with a person and a phone

Do these **on staging with a test shop** ([staging.md](staging.md)). On a real customer's store, do them only with the owner's approval; a test order or quote request lands in their inbox.

| Step | Pass when |
|---|---|
| Owner publishes | One owner tap makes the store public; the link is shown with Share |
| Share | Native share or copy gives the store link and a product link, both of which open signed out on a phone |
| Quote request | A customer sends one from the phone; the thank-you page says nothing was ordered or charged |
| Owner sees it | It appears once in *Online store → Quote requests*; a double tap or resend makes no duplicate |
| Owner alert | Visible and audible on an **open, unlocked** owner tab; the alert email arrives. Phones don't play sound in the background, so say so, never promise it |
| Order (only if the store has a pickup address and prices) | Guest order is stored once, the owner's bell rings once, and the order is marked *received*, not *paid* |
| Timing | Record product → publish and product → order or request in seconds; targets are in #1192 |

Record the time, the build (`/readyz` and the deployed commit), what passed, and what didn't, on #1198. Never post customer contact details.

## 3. Instructions to owners

Tell an owner only what the deployed product does: run step 1 first and read the page they will see. Don't name a button or a step that is still in an open pull request. One session owns the customer's status comment (on #1198 for Jared); instructions come only from there.
