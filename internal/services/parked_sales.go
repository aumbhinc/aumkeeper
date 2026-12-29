package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// ParkedSales parks and resumes counter sales (#443), so a cashier can serve
// the next customer while an interrupted sale waits. A parked sale posts no
// sale, payment or stock movement: it is the cart and nothing else. On
// resume, prices and stock are checked again and every change is listed
// before the cashier takes payment; the sale itself is still placed by the
// order page, through the normal order path.
type ParkedSales struct {
	Store    ParkedStore
	Products interface {
		GetProduct(ctx context.Context, workspaceID, id int) (domain.Product, error)
	}
	// Keep is how long a parked sale can be resumed. Zero means 12 hours,
	// the same as the order page's own draft.
	Keep time.Duration
	// Limit is how many parked sales a business can have open at once.
	// Zero means 20.
	Limit int
}

// ParkedStore is where parked sales live (repository.ParkedSales).
type ParkedStore interface {
	Create(ctx context.Context, ws, by int, key, label string, items int, payload json.RawMessage, expires time.Time) (repository.ParkedSale, error)
	Get(ctx context.Context, ws, id int) (repository.ParkedSale, error)
	ByKey(ctx context.Context, ws int, key string) (repository.ParkedSale, error)
	ListOpen(ctx context.Context, ws int) ([]repository.ParkedSale, error)
	CountOpen(ctx context.Context, ws int) (int, error)
	Close(ctx context.Context, ws, id, by int, status, key string) (repository.ParkedSale, error)
}

// ParkedCart is a cart as the order page keeps it.
type ParkedCart struct {
	Lines      []ParkedLine `json:"lines"`
	WalkIn     bool         `json:"walk_in"`
	CustomerID int          `json:"customer_id,omitempty"`
	Level      string       `json:"level"` // retail or wholesale
	OrderDisc  string       `json:"order_disc,omitempty"`
	Exempt     bool         `json:"exempt,omitempty"`
	Note       string       `json:"note,omitempty"`
	// Service is dine-in, takeaway or "" (not stated). Carts parked before
	// it existed read as "".
	Service string `json:"service,omitempty"`
	// Currency is the code the sale was parked in, set by the server.
	// Carts parked before it existed read as "" (US dollars).
	Currency string `json:"currency,omitempty"`
	// Date is the order date (YYYY-MM-DD) the cashier chose, or "" for
	// today, whichever day the sale is resumed (#1308).
	Date string `json:"date,omitempty"`
	// Token is the order form's one-time key. Parking uses it up: parking
	// the same cart again with it returns the same parked sale, and charging
	// with it is refused, so a till that lost the answer can't end up with both (#1391).
	Token string `json:"token,omitempty"`
}

// ParkedLine is one cart line. Unit is filled in by the server: the unit
// price in cents when the sale was parked.
type ParkedLine struct {
	ProductID int    `json:"id"`
	Pack      int    `json:"pack,omitempty"`
	Qty       int    `json:"qty"`
	Disc      string `json:"disc,omitempty"`
	Name      string `json:"name,omitempty"`
	Unit      int64  `json:"unit"`
}

// ParkedSummary is one parked sale on the list.
type ParkedSummary struct {
	ID       int       `json:"id"`
	Label    string    `json:"label"`
	Items    int       `json:"items"`
	Total    int64     `json:"total"` // cents, before discounts and tax, when parked
	ParkedBy string    `json:"parked_by"`
	ParkedAt time.Time `json:"parked_at"`
	Expires  time.Time `json:"expires_at"`
	// Products are the products on it, so a till showing only part of a
	// large catalog can load them before picking the sale up (#1391).
	Products []int `json:"products,omitempty"`
}

// ParkedChange is something that differs since the sale was parked.
type ParkedChange struct {
	ProductID int    `json:"id"`
	Pack      int    `json:"pack,omitempty"`
	Kind      string `json:"kind"` // price, stock or removed
	Message   string `json:"message"`
	Was       int64  `json:"was,omitempty"` // cents, for price
	Now       int64  `json:"now,omitempty"`
}

// ResumedSale is what the order page loads back.
type ResumedSale struct {
	ParkedSummary
	Cart    ParkedCart     `json:"cart"`
	Changes []ParkedChange `json:"changes"`
}

// ParkError is a problem the cashier can act on; Message says what to do.
// Gone means the parked sale is not available (another till took it, it
// was discarded or it expired).
type ParkError struct {
	Message string
	Gone    bool
	// Used means the cart's one-time key was used up before, by something
	// other than parking this same cart. The cart was not parked; the cashier
	// decides whether it is the same sale.
	Used bool
}

func (e *ParkError) Error() string { return e.Message }

const (
	maxParkedLines = 200
	maxParkedQty   = 100000
	maxParkedLabel = 60
	maxParkedNote  = 2000
)

func (s *ParkedSales) keep() time.Duration {
	if s.Keep > 0 {
		return s.Keep
	}
	return 12 * time.Hour
}

func (s *ParkedSales) limit() int {
	if s.Limit > 0 {
		return s.Limit
	}
	return 20
}

// unitPrice is what one selling unit of a line costs now, as the order page
// and OrderService price it. ok is false when the product or pack can't be
// sold any more.
func unitPrice(p domain.Product, pack int, level string, qty int) (cents int64, units int, ok bool) {
	if p.Status != "" && p.Status != domain.ProductStatusActive {
		return 0, 0, false
	}
	if pack == 0 {
		c, _ := domain.SellPrice(p.Price, p.WholesalePrice, p.Tiers, level, qty)
		return c, 1, true
	}
	for _, k := range p.Packs {
		if k.ID == pack && k.Active {
			c, _ := domain.SellPrice(k.Price, k.WholesalePrice, k.Tiers, level, qty)
			return c, k.Units, true
		}
	}
	return 0, 0, false
}

// Park stores a cart. Every product must still be for sale in this
// business; prices are taken from the catalog, not from the page.
func (s *ParkedSales) Park(ctx context.Context, ws int, by domain.User, label string, cart ParkedCart) (ParkedSummary, error) {
	cart.Token = clientKey(cart.Token)
	if cart.Token != "" {
		switch p, err := s.Store.ByKey(ctx, ws, cart.Token); {
		case err == nil:
			return parkedAs(p, cart)
		case !errors.Is(err, repository.ErrNotFound):
			return ParkedSummary{}, err
		}
	}
	label = strings.TrimSpace(label)
	if utf8.RuneCountInString(label) > maxParkedLabel {
		return ParkedSummary{}, &ParkError{Message: fmt.Sprintf("Keep the name to %d characters.", maxParkedLabel)}
	}
	if len(cart.Lines) == 0 {
		return ParkedSummary{}, &ParkError{Message: "Add something to the sale before parking it."}
	}
	if len(cart.Lines) > maxParkedLines {
		return ParkedSummary{}, &ParkError{Message: fmt.Sprintf("A parked sale can have up to %d lines.", maxParkedLines)}
	}
	if utf8.RuneCountInString(cart.Note) > maxParkedNote {
		return ParkedSummary{}, &ParkError{Message: "The note is too long to park."}
	}
	if utf8.RuneCountInString(cart.OrderDisc) > 20 {
		return ParkedSummary{}, &ParkError{Message: "The discount is not readable."}
	}
	if !domain.ValidOrderService(cart.Service) {
		return ParkedSummary{}, &ParkError{Message: "Choose dine-in, takeaway or Not stated, then park the sale."}
	}
	// The same check as placing an order: any date that reads. Charging
	// still refuses any day but today.
	if cart.Date = strings.TrimSpace(cart.Date); cart.Date != "" {
		if _, err := time.Parse(time.DateOnly, cart.Date); err != nil {
			return ParkedSummary{}, &ParkError{Message: "Enter a date such as 2026-12-06, then park the sale."}
		}
	}
	switch cart.Level {
	case "":
		cart.Level = domain.PriceLevelRetail
	case domain.PriceLevelRetail, domain.PriceLevelWholesale:
	default:
		return ParkedSummary{}, &ParkError{Message: "That price level is not known."}
	}
	if cart.WalkIn || cart.CustomerID < 0 {
		cart.CustomerID = 0
	}
	items := 0
	for i := range cart.Lines {
		l := &cart.Lines[i]
		if l.Qty <= 0 || l.Qty > maxParkedQty || l.ProductID <= 0 || l.Pack < 0 || utf8.RuneCountInString(l.Disc) > 20 {
			return ParkedSummary{}, &ParkError{Message: "A line in this sale is not readable. Check the quantities."}
		}
		p, err := s.Products.GetProduct(ctx, ws, l.ProductID)
		if errors.Is(err, ErrProductNotFound) {
			return ParkedSummary{}, &ParkError{Message: "A product in this sale is not in your catalog any more. Remove it, then park the sale."}
		}
		if err != nil {
			return ParkedSummary{}, err
		}
		unit, _, ok := unitPrice(p, l.Pack, cart.Level, l.Qty)
		if !ok {
			return ParkedSummary{}, &ParkError{Message: p.Name + " can't be sold right now. Remove it, then park the sale."}
		}
		l.Unit, l.Name = unit, p.Name
		items += l.Qty
	}
	open, err := s.Store.CountOpen(ctx, ws)
	if err != nil {
		return ParkedSummary{}, err
	}
	if open >= s.limit() {
		return ParkedSummary{}, &ParkError{Message: fmt.Sprintf("You already have %d parked sales. Finish or discard one first.", open)}
	}
	payload, err := json.Marshal(cart)
	if err != nil {
		return ParkedSummary{}, err
	}
	saved, err := s.Store.Create(ctx, ws, by.ID, cart.Token, label, items, payload, time.Now().Add(s.keep()))
	var placed *repository.ErrAlreadyPlaced
	if errors.As(err, &placed) {
		return ParkedSummary{}, &ParkError{Used: true, Message: "An earlier try at this sale was already recorded as paid or saved (see Orders), so this one was not parked. " +
			"Clear it if it is the same sale. Keep it only for what the recorded one doesn’t have."}
	}
	if err != nil {
		return ParkedSummary{}, err
	}
	return parkedAs(saved, cart)
}

// parkedAs answers a request to park cart whose key was used up by p. Only
// the same cart, still waiting, is the same request sent again. Anything else
// was not parked: another tab parked an earlier version of the sale, or it
// has since been picked up, thrown away or started over.
func parkedAs(p repository.ParkedSale, cart ParkedCart) (ParkedSummary, error) {
	var was ParkedCart
	if err := json.Unmarshal(p.Payload, &was); err != nil {
		return ParkedSummary{}, fmt.Errorf("parked sale %d: %w", p.ID, err)
	}
	name := func(n string) string {
		if n == "" {
			return "someone on your team"
		}
		return n
	}
	const choose = " Clear it if it is the same sale, so nothing is charged twice. Keep it only if it still has to be rung up."
	var msg string
	switch {
	case len(was.Lines) == 0:
		msg = "This sale was started over, so it was not parked or charged." + choose
	case p.Status == repository.ParkedResumed:
		msg = "This sale was already parked, and " + name(p.ClosedByName) + " picked it up." + choose
	case p.Status == repository.ParkedDiscarded:
		msg = "This sale was already parked, and " + name(p.ClosedByName) + " discarded it." + choose
	case !p.ExpiresAt.After(time.Now()):
		msg = "This sale was parked earlier, but it expired." + choose
	case !sameCart(was, cart):
		items := "1 item"
		if p.Items != 1 {
			items = fmt.Sprintf("%d items", p.Items)
		}
		msg = "Another version of this sale, with " + items + ", was already parked by " + name(p.ParkedByName) + " and is in Parked sales. This one was not parked. " +
			"Keep it to go on here, then discard the parked one. Or clear it here and resume the parked one."
	default:
		return summarize(p, cartTotal(was)), nil
	}
	return ParkedSummary{}, &ParkError{Message: msg, Used: true}
}

// sameCart reports whether two carts are the same sale to the cashier: what
// is sold, how many, the discounts, the customer, the note and the options.
func sameCart(a, b ParkedCart) bool {
	plain := func(c ParkedCart) ParkedCart {
		c.Token, c.Level = "", "" // the level follows from the customer
		if c.WalkIn || c.CustomerID <= 0 {
			c.WalkIn, c.CustomerID = true, 0
		}
		c.OrderDisc, c.Note, c.Date = strings.TrimSpace(c.OrderDisc), strings.TrimSpace(c.Note), strings.TrimSpace(c.Date)
		c.Lines = slices.Clone(c.Lines)
		for i, l := range c.Lines {
			// Name and price are the server's own, taken when it was parked.
			c.Lines[i] = ParkedLine{ProductID: l.ProductID, Pack: l.Pack, Qty: l.Qty, Disc: strings.TrimSpace(l.Disc)}
		}
		return c
	}
	return reflect.DeepEqual(plain(a), plain(b))
}

func summarize(p repository.ParkedSale, total int64) ParkedSummary {
	by := p.ParkedByName
	if by == "" {
		by = "Someone on your team"
	}
	return ParkedSummary{ID: p.ID, Label: p.Label, Items: p.Items, Total: total, ParkedBy: by, ParkedAt: p.CreatedAt, Expires: p.ExpiresAt}
}

func cartTotal(c ParkedCart) int64 {
	var t int64
	for _, l := range c.Lines {
		t += l.Unit * int64(l.Qty)
	}
	return t
}

// List returns the business's open parked sales, oldest first, with who
// parked each one and when.
func (s *ParkedSales) List(ctx context.Context, ws int) ([]ParkedSummary, error) {
	rows, err := s.Store.ListOpen(ctx, ws)
	if err != nil {
		return nil, err
	}
	out := make([]ParkedSummary, 0, len(rows))
	for _, r := range rows {
		var c ParkedCart
		_ = json.Unmarshal(r.Payload, &c)
		sum := summarize(r, cartTotal(c))
		for _, l := range c.Lines {
			sum.Products = append(sum.Products, l.ProductID)
		}
		out = append(out, sum)
	}
	return out, nil
}

// closed explains why a parked sale can't be resumed or discarded.
func (s *ParkedSales) closed(ctx context.Context, ws, id int) error {
	p, err := s.Store.Get(ctx, ws, id)
	if err != nil {
		return &ParkError{Message: "That parked sale is not available.", Gone: true}
	}
	who := p.ClosedByName
	if who == "" {
		who = "someone on your team"
	}
	switch {
	case p.Status == repository.ParkedResumed:
		return &ParkError{Message: "That sale was already picked up by " + who + ".", Gone: true}
	case p.Status == repository.ParkedDiscarded:
		return &ParkError{Message: "That parked sale was discarded by " + who + ".", Gone: true}
	default:
		return &ParkError{Message: "That parked sale expired. Start the sale again.", Gone: true}
	}
}

// Resume takes a parked sale off the list and returns its cart with today's
// prices, plus every price, stock and catalog change since it was parked.
// Only one till can resume a parked sale. key names its request ("" for
// none), so it can ask again when the answer was lost.
func (s *ParkedSales) Resume(ctx context.Context, ws, id int, by domain.User, key string) (ResumedSale, error) {
	p, err := s.Store.Close(ctx, ws, id, by.ID, repository.ParkedResumed, clientKey(key))
	if errors.Is(err, repository.ErrNotFound) {
		return ResumedSale{}, &ParkError{Message: "That parked sale is not available.", Gone: true}
	}
	if errors.Is(err, repository.ErrParkedClosed) {
		return ResumedSale{}, s.closed(ctx, ws, id)
	}
	if err != nil {
		return ResumedSale{}, err
	}
	var cart ParkedCart
	if err := json.Unmarshal(p.Payload, &cart); err != nil {
		return ResumedSale{}, fmt.Errorf("parked sale %d: %w", id, err)
	}
	out := ResumedSale{ParkedSummary: summarize(p, cartTotal(cart)), Changes: []ParkedChange{}}
	money := currency.For(cart.Currency).Plain
	kept := cart.Lines[:0]
	type stockUse struct {
		name  string
		used  int
		stock int
	}
	use := map[int]*stockUse{}
	var order []int
	for _, l := range cart.Lines {
		prod, err := s.Products.GetProduct(ctx, ws, l.ProductID)
		if err != nil && !errors.Is(err, ErrProductNotFound) {
			return ResumedSale{}, err
		}
		var unit int64
		units, ok := 0, false
		if err == nil {
			unit, units, ok = unitPrice(prod, l.Pack, cart.Level, l.Qty)
		}
		if !ok {
			name := l.Name
			if name == "" {
				name = "A product"
			}
			out.Changes = append(out.Changes, ParkedChange{ProductID: l.ProductID, Pack: l.Pack, Kind: "removed",
				Message: name + " can't be sold any more, so it was taken off the sale."})
			continue
		}
		if unit != l.Unit {
			out.Changes = append(out.Changes, ParkedChange{ProductID: l.ProductID, Pack: l.Pack, Kind: "price", Was: l.Unit, Now: unit,
				Message: fmt.Sprintf("%s is now %s each (was %s).", prod.Name, money(unit), money(l.Unit))})
		}
		l.Unit, l.Name = unit, prod.Name
		kept = append(kept, l)
		u, seen := use[prod.ID]
		if !seen {
			u = &stockUse{name: prod.Name, stock: prod.SellableStock()}
			use[prod.ID] = u
			order = append(order, prod.ID)
		}
		u.used += l.Qty * units
	}
	for _, pid := range order {
		if u := use[pid]; u.used > u.stock {
			out.Changes = append(out.Changes, ParkedChange{ProductID: pid, Kind: "stock",
				Message: fmt.Sprintf("Only %d of %s on hand now; this sale needs %d.", max(u.stock, 0), u.name, u.used)})
		}
	}
	cart.Lines, cart.Token = kept, ""
	out.Cart = cart
	out.Total = cartTotal(cart)
	return out, nil
}

// Discard throws a parked sale away. Nothing was recorded, so nothing is
// undone.
func (s *ParkedSales) Discard(ctx context.Context, ws, id int, by domain.User) error {
	_, err := s.Store.Close(ctx, ws, id, by.ID, repository.ParkedDiscarded, "")
	switch {
	case errors.Is(err, repository.ErrNotFound):
		return &ParkError{Message: "That parked sale is not available.", Gone: true}
	case errors.Is(err, repository.ErrParkedClosed):
		return s.closed(ctx, ws, id)
	}
	return err
}
