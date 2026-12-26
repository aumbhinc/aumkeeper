package handlers

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strconv"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/httpsec"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5"
)

type cartLine struct {
	ID       int
	Name     string
	Variant  string
	Price    int64
	Quantity int
	Total    int64
}

// cartLifetime is how long a guest cart is kept on the shopper's device
// after its last change, in seconds. The cart page says so.
const cartLifetime = 86400

// cartIssue is why a cart line cannot be kept as it was.
type cartIssue struct {
	Gone bool // no longer sold here (hidden, paused or removed)
	Name string
	Over bool // more than can be ordered now; how many can be is never said
}

// cartCheck is the saved cart priced against the store as it is now.
type cartCheck struct {
	Lines    []cartLine
	Items    []cartQuantity // the lines that stay, at the quantity that stays
	Prices   map[int]int64  // today's price in cents for each line that stays
	Subtotal int64
	Notes    []string // what changed since the shopper last saw the cart
	Issues   map[int]cartIssue
	Changed  bool
}

// checkCart prices items at today's online prices and stock. A line that
// is no longer sold or is sold out is dropped, a quantity above what the
// store has is kept and flagged (the shopper lowers it; the number in
// stock is never stated or implied), and a price that differs from the one seen when the
// cart was saved (seen) is reported. Every change is explained in Notes.
// Pricing, stock and checkout rules are not touched: it only reads.
func checkCart(ctx context.Context, db repository.CommerceDB, store repository.Storefront, items []cartQuantity, seen map[int]int64) (cartCheck, error) {
	out := cartCheck{Prices: map[int]int64{}, Issues: map[int]cartIssue{}}
	cur := currency.For(store.Currency)
	for _, item := range items {
		line := cartLine{ID: item.ID, Quantity: item.Quantity}
		var stock int
		err := db.QueryRow(ctx, `SELECT p.name,p.variant,(p.online_price*100)::bigint,p.stock_quantity FROM products p JOIN storefronts s ON s.workspace_id=p.workspace_id WHERE s.slug=$1 AND s.workspace_id=$2 AND s.enabled AND p.id=$3 AND p.online_published AND p.status='active' AND p.online_price IS NOT NULL AND (p.online_pickup OR p.online_delivery OR p.online_shipping)`, store.Slug, store.WorkspaceID, item.ID).Scan(&line.Name, &line.Variant, &line.Price, &stock)
		if errors.Is(err, pgx.ErrNoRows) {
			out.Issues[item.ID] = cartIssue{Gone: true}
			out.Notes = append(out.Notes, "An item the store no longer sells was taken out of your cart.")
			out.Changed = true
			continue
		}
		if err != nil {
			return cartCheck{}, err
		}
		label := cartLabel(line)
		requestable := false
		if stock == 0 {
			requestable, err = repository.CanRequestPickup(ctx, db, store, item.ID)
			if err != nil {
				return cartCheck{}, err
			}
		}
		switch {
		case requestable:
			out.Notes = append(out.Notes, label+": The store must confirm availability before pickup.")
		case stock <= 0:
			out.Issues[item.ID] = cartIssue{Name: label}
			out.Notes = append(out.Notes, label+" is sold out, so it was taken out of your cart.")
			out.Changed = true
			continue
		case stock < item.Quantity:
			out.Issues[item.ID] = cartIssue{Name: label, Over: true}
			out.Notes = append(out.Notes, label+": More than is available right now. Choose a smaller quantity.")
		}
		if was, ok := seen[item.ID]; ok && was != line.Price {
			out.Notes = append(out.Notes, "The price of "+label+" changed from "+cur.Plain(was)+" to "+cur.Plain(line.Price)+".")
			out.Changed = true
		} else if !ok {
			out.Changed = true // prices were not recorded yet: record them
		}
		line.Total = line.Price * int64(line.Quantity)
		out.Subtotal += line.Total
		out.Lines = append(out.Lines, line)
		out.Items = append(out.Items, cartQuantity{ID: item.ID, Quantity: line.Quantity})
		out.Prices[item.ID] = line.Price
	}
	return out, nil
}

func cartLabel(l cartLine) string {
	if l.Variant != "" {
		return l.Name + " (" + l.Variant + ")"
	}
	return l.Name
}

// storeTax is how the store's sales are taxed now.
func storeTax(ctx context.Context, db repository.CommerceDB, store repository.Storefront) (domain.SaleTax, error) {
	var t domain.SaleTax
	err := db.QueryRow(ctx, `SELECT sales_tax_rate::float8, prices_include_tax FROM workspaces WHERE id=$1`, store.WorkspaceID).Scan(&t.Rate, &t.Inclusive)
	return t, err
}

// Cart quantities persist in a store-path cookie; all values remain untrusted.
// No stock is reserved and no order is created here.
func NewCartHandler(db repository.CommerceDB, ordering bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		slug := r.PathValue("slug")
		store, err := repository.PublicStorefront(r.Context(), db, slug)
		if errors.Is(err, pgx.ErrNoRows) {
			StorefrontNotFound(w, r)
			return
		}
		if err != nil {
			http.Error(w, "Store unavailable", http.StatusServiceUnavailable)
			return
		}
		saved, seen := readCart(r, store.WorkspaceID)
		r.Body = http.MaxBytesReader(w, r.Body, 16384)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Invalid cart", http.StatusBadRequest)
			return
		}
		if len(r.PostForm) > 100 {
			http.Error(w, "Too many cart items", http.StatusBadRequest)
			return
		}
		view := struct {
			Slug     string
			Currency string
			Lines    []cartLine
			Subtotal int64
			Ordering bool
			Pickup   pickupState
			Notes    []string
			TaxNote  string
		}{Slug: store.Slug, Currency: store.Currency, Ordering: ordering && store.PickupLocationReady()}
		if view.Ordering && r.Method == http.MethodGet {
			view.Pickup = pickupFor(r, db, store)
		}
		added, err := parseCartQuantities(r.PostForm)
		if err != nil {
			renderShopMessage(w, http.StatusBadRequest, "Check the quantities", "Use whole numbers from 0 to 100, for up to 50 different items. Nothing was added, and your saved cart hasn't changed.", "/shop/"+store.Slug, "Back to the store")
			return
		}
		adding := r.Method == http.MethodPost && r.URL.Query().Get("replace") != "1"
		items := added
		switch {
		case r.Method == http.MethodGet:
			items = saved
		case adding:
			items, err = mergeCartQuantities(saved, added)
			if err != nil {
				renderShopMessage(w, http.StatusBadRequest, "That's more than one cart can hold", "One cart holds up to 100 of each item and 50 different items. Nothing was added, and your saved cart hasn't changed.", "/shop/"+store.Slug+"/cart", "Review your cart")
				return
			}
		}
		// The remove button of a saved line leaves the rest as shown.
		if rm, err := strconv.Atoi(r.URL.Query().Get("remove")); err == nil && !adding && r.Method == http.MethodPost {
			kept := items[:0:0]
			for _, it := range items {
				if it.ID != rm {
					kept = append(kept, it)
				}
			}
			items = kept
		}
		check, err := checkCart(r.Context(), db, store, items, seen)
		if err != nil {
			http.Error(w, "Cart unavailable", http.StatusServiceUnavailable)
			return
		}
		// Something added, or a quantity set to a new value, that cannot be
		// ordered is refused with a reason (never a stock figure), and the
		// saved cart is left exactly as it was. Lines the form repeats
		// unchanged are not refused, so one over-quantity line does not
		// block removing another.
		guard := added
		if !adding {
			guard = nil
			if r.Method == http.MethodPost {
				held := map[int]int{}
				for _, it := range saved {
					held[it.ID] = it.Quantity
				}
				for _, a := range added {
					if q, ok := held[a.ID]; !ok || q != a.Quantity {
						guard = append(guard, a)
					}
				}
			}
		}
		{
			for _, a := range guard {
				if is, bad := check.Issues[a.ID]; bad {
					text := "The store doesn't have that many right now. Try a smaller quantity."
					title := "Not enough in stock"
					switch {
					case is.Gone:
						title, text = "Not available", "That item isn't sold online right now."
					case !is.Over:
						title, text = "Sold out", is.Name+" is sold out right now."
					default:
						text = "The store doesn't have that many " + is.Name + " right now. Try a smaller quantity."
					}
					renderShopMessage(w, http.StatusConflict, title, text, "/shop/"+store.Slug, "Back to the store")
					return
				}
			}
		}
		tax, err := storeTax(r.Context(), db, store)
		if err != nil {
			http.Error(w, "Cart unavailable", http.StatusServiceUnavailable)
			return
		}
		// A category can carry tax where the business's own rate is none.
		taxes, err := repository.ProductTaxes(r.Context(), db, store.WorkspaceID, cartIDs(check.Items))
		if err != nil {
			http.Error(w, "Cart unavailable", http.StatusServiceUnavailable)
			return
		}
		for _, t := range taxes {
			tax.Rate = max(tax.Rate, t.Rate)
		}
		switch {
		case store.Tax.Quiet(tax.Rate) || (tax.Inclusive && tax.Rate == 0):
		case tax.Inclusive:
			view.TaxNote = "Prices include " + store.Tax.Inline() + "."
		default:
			view.TaxNote = store.Tax.Label() + " is added at checkout."
		}
		view.Lines, view.Subtotal, view.Notes = check.Lines, check.Subtotal, check.Notes
		// A page reached from another site may show the corrected cart but
		// does not rewrite it.
		if r.Method == http.MethodPost || (check.Changed && httpsec.IsSameOrigin(r)) {
			if len(check.Items) == 0 && r.Method == http.MethodGet {
				setCartCookie(w, r, store.Slug, "", -1)
			} else {
				setCartCookie(w, r, store.Slug, encodeCart(store.WorkspaceID, check.Items, check.Prices), cartLifetime)
			}
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = commercePages.ExecuteTemplate(w, "cart.html", view)
	})
}

// encodeCart is the cart cookie's value. The prices let the cart page tell
// the shopper when one changed; they are dropped if the cookie would grow
// too large to be read back.
func encodeCart(workspaceID int, items []cartQuantity, prices map[int]int64) string {
	data, _ := json.Marshal(cartCookie{WorkspaceID: workspaceID, Items: items, Prices: prices})
	if len(data) > 2700 {
		data, _ = json.Marshal(cartCookie{WorkspaceID: workspaceID, Items: items})
	}
	return base64.RawURLEncoding.EncodeToString(data)
}

// setCartCookie saves the cart for the whole store (/shop/{slug}), so the
// catalog can show what is in it (issue 522). maxAge < 0 empties it.
//
// Carts used to be saved under /shop/{slug}/cart. A browser that still holds
// that copy sends it ahead of the store-wide one on cart pages, so it is
// retired when the request carries a cart cookie, and always when the cart
// is being emptied (an order placed or repeated), so no copy survives to
// invite a second order. Saving a cart for a browser without one sends
// exactly one host-only Set-Cookie, the cart itself (the storefront
// host-routing and checkout release gates hold add-to-cart to that).
func setCartCookie(w http.ResponseWriter, r *http.Request, slug, value string, maxAge int) {
	if _, err := r.Cookie("aum_cart"); err == nil || maxAge < 0 {
		// Retire the old copy first, then save: a client that keys
		// cookies by name alone then still ends with the current cart.
		http.SetCookie(w, &http.Cookie{Name: "aum_cart", Path: "/shop/" + slug + "/cart", MaxAge: -1, HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
	}
	http.SetCookie(w, &http.Cookie{Name: "aum_cart", Value: value, Path: "/shop/" + slug, MaxAge: maxAge, HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
}

// cartSummary counts the saved cart's items that can still be ordered and
// totals them at today's online prices, for the store page. Lines that
// can no longer be ordered are left out; the cart page explains them.
func cartSummary(ctx context.Context, db repository.CommerceDB, store repository.Storefront, items []cartQuantity) (count int, cents int64, err error) {
	if len(items) == 0 {
		return 0, 0, nil
	}
	ids := make([]int64, 0, len(items))
	qty := make(map[int]int, len(items))
	for _, it := range items {
		ids = append(ids, int64(it.ID))
		qty[it.ID] = it.Quantity
	}
	rows, err := db.Query(ctx, `SELECT p.id,(p.online_price*100)::bigint FROM products p JOIN storefronts s ON s.workspace_id=p.workspace_id
		WHERE s.slug=$1 AND s.workspace_id=$2 AND s.enabled AND p.id = ANY($3::bigint[]) AND p.online_published AND p.status='active'
		AND p.online_price IS NOT NULL AND (p.online_pickup OR p.online_delivery OR p.online_shipping)`, store.Slug, store.WorkspaceID, ids)
	if err != nil {
		return 0, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int
		var price int64
		if err := rows.Scan(&id, &price); err != nil {
			return 0, 0, err
		}
		count += qty[id]
		cents += price * int64(qty[id])
	}
	return count, cents, rows.Err()
}

func cartIDs(items []cartQuantity) []int {
	ids := make([]int, len(items))
	for i, it := range items {
		ids[i] = it.ID
	}
	return ids
}

type cartQuantity struct {
	ID       int
	Quantity int
}

func parseCartQuantities(form url.Values) ([]cartQuantity, error) {
	if len(form) > 100 {
		return nil, errors.New("too many fields")
	}
	var items []cartQuantity
	for key, values := range form {
		if len(key) < 5 || key[:4] != "qty_" || len(values) != 1 {
			return nil, errors.New("invalid cart item")
		}
		id, e1 := strconv.Atoi(key[4:])
		// A box cleared on a phone arrives blank: none of that item (#1362).
		if values[0] == "" {
			values = []string{"0"}
		}
		qty, e2 := strconv.Atoi(values[0])
		if e1 != nil || e2 != nil || id <= 0 || qty < 0 || qty > 100 || key != "qty_"+strconv.Itoa(id) {
			return nil, errors.New("invalid quantity")
		}
		if qty > 0 {
			items = append(items, cartQuantity{ID: id, Quantity: qty})
		}
	}
	if len(items) > 50 {
		return nil, errors.New("too many selected items")
	}
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	return items, nil
}

type cartCookie struct {
	WorkspaceID int
	Items       []cartQuantity
	// Prices (cents) when the cart was last saved; absent in older carts.
	Prices map[int]int64 `json:",omitempty"`
}

func readCartCookie(r *http.Request, workspaceID int) []cartQuantity {
	items, _ := readCart(r, workspaceID)
	return items
}

// readCart reads the saved cart of one store, and the prices it was saved
// at. A cart saved for another store reads as empty.
func readCart(r *http.Request, workspaceID int) ([]cartQuantity, map[int]int64) {
	cookie, err := r.Cookie("aum_cart")
	if err != nil || len(cookie.Value) > 3800 {
		return nil, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(cookie.Value)
	if err != nil {
		return nil, nil
	}
	var saved cartCookie
	if json.Unmarshal(raw, &saved) != nil || saved.WorkspaceID != workspaceID || len(saved.Items) > 50 {
		return nil, nil
	}
	form := make(url.Values)
	for _, item := range saved.Items {
		key := "qty_" + strconv.Itoa(item.ID)
		form.Add(key, strconv.Itoa(item.Quantity))
	}
	items, err := parseCartQuantities(form)
	if err != nil {
		return nil, nil
	}
	return items, saved.Prices
}

func mergeCartQuantities(saved, added []cartQuantity) ([]cartQuantity, error) {
	form := make(url.Values)
	for _, item := range saved {
		form.Set("qty_"+strconv.Itoa(item.ID), strconv.Itoa(item.Quantity))
	}
	for _, item := range added {
		key := "qty_" + strconv.Itoa(item.ID)
		old, _ := strconv.Atoi(form.Get(key))
		form.Set(key, strconv.Itoa(old+item.Quantity))
	}
	return parseCartQuantities(form)
}
