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

	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5"
)

type cartLine struct {
	ID       int
	Name     string
	Price    int64
	Quantity int
	Total    int64
}

// Cart quantities persist in a tenant-path cookie; all values remain untrusted.
// No stock is reserved and no order is created here.
func NewCartHandler(db repository.CommerceDB, ordering bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		slug := r.PathValue("slug")
		store, err := repository.PublicStorefront(r.Context(), db, slug)
		if errors.Is(err, pgx.ErrNoRows) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			http.Error(w, "Store unavailable", http.StatusServiceUnavailable)
			return
		}
		saved := readCartCookie(r, store.WorkspaceID)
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
			Lines    []cartLine
			Subtotal int64
			Ordering bool
			Pickup   pickupState
		}{Slug: store.Slug, Ordering: ordering && store.PickupLocationReady()}
		if view.Ordering && r.Method == http.MethodGet {
			view.Pickup = pickupFor(r, db, store)
		}
		items, err := parseCartQuantities(r.PostForm)
		if err != nil {
			http.Error(w, "Invalid cart quantities", http.StatusBadRequest)
			return
		}
		if r.Method == http.MethodGet {
			items = saved
		} else if r.URL.Query().Get("replace") != "1" {
			items, err = mergeCartQuantities(saved, items)
			if err != nil {
				http.Error(w, "Cart limit exceeded", http.StatusBadRequest)
				return
			}
		}
		for _, item := range items {
			id, qty := item.ID, item.Quantity
			line := cartLine{ID: id, Quantity: qty}
			var stock int
			err := db.QueryRow(r.Context(), `SELECT p.name,(p.online_price*100)::bigint,p.stock_quantity FROM products p JOIN storefronts s ON s.workspace_id=p.workspace_id WHERE s.slug=$1 AND s.workspace_id=$2 AND s.enabled AND p.id=$3 AND p.online_published AND p.status='active' AND p.online_price IS NOT NULL AND (p.online_pickup OR p.online_delivery OR p.online_shipping)`, slug, store.WorkspaceID, id).Scan(&line.Name, &line.Price, &stock)
			if errors.Is(err, pgx.ErrNoRows) || (err == nil && stock < qty) {
				renderShopMessage(w, http.StatusConflict, "Not enough in stock", "The store doesn't have that many right now. Try a smaller quantity.", "/shop/"+store.Slug, "Back to the store")
				return
			}
			if err != nil {
				http.Error(w, "Cart unavailable", http.StatusServiceUnavailable)
				return
			}
			line.Total = line.Price * int64(qty)
			view.Subtotal += line.Total
			view.Lines = append(view.Lines, line)
		}
		if r.Method == http.MethodPost {
			data, _ := json.Marshal(cartCookie{WorkspaceID: store.WorkspaceID, Items: items})
			setCartCookie(w, r, store.Slug, base64.RawURLEncoding.EncodeToString(data), 86400)
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = commercePages.ExecuteTemplate(w, "cart.html", view)
	})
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
}

func readCartCookie(r *http.Request, workspaceID int) []cartQuantity {
	cookie, err := r.Cookie("aum_cart")
	if err != nil || len(cookie.Value) > 3800 {
		return nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(cookie.Value)
	if err != nil {
		return nil
	}
	var saved cartCookie
	if json.Unmarshal(raw, &saved) != nil || saved.WorkspaceID != workspaceID || len(saved.Items) > 50 {
		return nil
	}
	form := make(url.Values)
	for _, item := range saved.Items {
		key := "qty_" + strconv.Itoa(item.ID)
		form.Add(key, strconv.Itoa(item.Quantity))
	}
	items, err := parseCartQuantities(form)
	if err != nil {
		return nil
	}
	return items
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
