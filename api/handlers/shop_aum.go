package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"aumkeeper/internal/assistant"
	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/httpsec"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/shopaum"

	"github.com/jackc/pgx/v5"
)

// Aum in a customer's store (#1746):
//
//	POST /shop/{slug}/aum   {"text": "order coke classic 20oz", "talk": {...}}
//	POST /shop/{slug}/aum   {"do": {"verb": "add", "product": 7, "quantity": 1}}
//
// It finds products in this store's own published catalog and changes the
// visitor's cart, through the same price, stock and quantity checks as the
// cart page. It uses no AI model and calls no other service. What is typed
// is not stored or logged. It never places an order: checkout is a page
// where the customer confirms.

const (
	maxShopAumBody  = 4*shopaum.MaxText + 1024
	maxShopAumCards = 12
)

type shopAumTalk struct {
	Shown    []int        `json:"shown,omitempty"`
	Quantity int          `json:"quantity,omitempty"`
	Verb     shopaum.Verb `json:"verb,omitempty"`
	Last     int          `json:"last,omitempty"`
}

type shopAumDo struct {
	Verb     shopaum.Verb `json:"verb"`
	Product  int          `json:"product"`
	Quantity int          `json:"quantity"`
}

type shopAumRequest struct {
	Text string      `json:"text"`
	Do   *shopAumDo  `json:"do"`
	Talk shopAumTalk `json:"talk"`
}

// shopAumCard is one product shown in the conversation. Do is what its
// button does; without one it can't be ordered now and Note says why.
type shopAumCard struct {
	Name  string     `json:"name"`
	Price string     `json:"price"`
	Note  string     `json:"note"`
	Href  string     `json:"href"`
	Photo string     `json:"photo,omitempty"`
	Do    *shopAumDo `json:"do,omitempty"`
}

type shopAumCart struct {
	Count   int    `json:"count"`
	Total   string `json:"total"`
	Changed bool   `json:"changed"`
}

type shopAumReply struct {
	Kind     string           `json:"kind"` // "answer" or "error"
	Message  string           `json:"message"`
	Products []shopAumCard    `json:"products,omitempty"`
	Links    []assistant.Link `json:"links,omitempty"`
	Cart     *shopAumCart     `json:"cart,omitempty"`
	Talk     shopAumTalk      `json:"talk"`
}

func writeShopAum(w http.ResponseWriter, status int, r shopAumReply) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(r)
}

func shopAumError(w http.ResponseWriter, status int, message string) {
	writeShopAum(w, status, shopAumReply{Kind: "error", Message: message})
}

// shopAumCatalogs keeps each store's searchable names for a few seconds, so
// a conversation doesn't read a big catalog again for every sentence. Only
// names come from it: price, availability and whether a product is still
// published are read again for every product shown or put in a cart.
type shopAumCatalogs struct {
	mu   sync.Mutex
	byID map[int]*shopAumCatalog
}

type shopAumCatalog struct {
	mu    sync.Mutex // held while reading, so a busy store is read once
	names *shopaum.Catalog
	until time.Time
}

const (
	shopAumFresh  = 20 * time.Second
	shopAumStores = 32
)

func (s *shopAumCatalogs) get(ctx context.Context, db repository.CommerceDB, store repository.Storefront) (*shopaum.Catalog, error) {
	s.mu.Lock()
	kept := s.byID[store.WorkspaceID]
	if kept == nil {
		if s.byID == nil || len(s.byID) >= shopAumStores {
			s.byID = map[int]*shopAumCatalog{}
		}
		kept = &shopAumCatalog{}
		s.byID[store.WorkspaceID] = kept
	}
	s.mu.Unlock()
	kept.mu.Lock()
	defer kept.mu.Unlock()
	if kept.names != nil && time.Now().Before(kept.until) {
		return kept.names, nil
	}
	products, err := repository.PublicCatalogIndex(ctx, db, store)
	if err != nil {
		return nil, err
	}
	kept.names = shopaum.NewCatalog(products, func(p shopaum.Product) bool {
		return domain.LooksAgeRestricted(p.Name, p.Category, p.Brand) != ""
	})
	kept.until = time.Now().Add(shopAumFresh)
	return kept.names, nil
}

// NewShopAumHandler serves Aum in the stores of db.
func NewShopAumHandler(db repository.CommerceDB, ordering bool) http.Handler {
	var catalogs shopAumCatalogs
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if !httpsec.IsSameOrigin(r) {
			shopAumError(w, http.StatusForbidden, "Open the store and ask there.")
			return
		}
		if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" {
			shopAumError(w, http.StatusUnsupportedMediaType, "Send the request as JSON.")
			return
		}
		var req shopAumRequest
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxShopAumBody))
		if err := dec.Decode(&req); err != nil || dec.More() || len([]rune(req.Text)) > shopaum.MaxText {
			shopAumError(w, http.StatusBadRequest, "I couldn't read that. Try a shorter request.")
			return
		}
		const down = "I can't reach the store's catalog right now. Nothing in your cart changed. Try again in a moment."
		store, err := repository.PublicStorefront(r.Context(), db, r.PathValue("slug"))
		if errors.Is(err, pgx.ErrNoRows) {
			shopAumError(w, http.StatusNotFound, "This store isn't online right now.")
			return
		}
		if err != nil {
			shopAumError(w, http.StatusServiceUnavailable, down)
			return
		}
		if store.AgeGate > 0 && !ageConfirmed(r, store) {
			writeShopAum(w, http.StatusOK, shopAumReply{Kind: "answer",
				Message: "This store asks customers to confirm their age first. Then I can help you shop.",
				Links:   []assistant.Link{{Label: "Go to the store", Href: "/shop/" + store.Slug}}})
			return
		}
		catalog, err := catalogs.get(r.Context(), db, store)
		if err != nil {
			log.Printf("shop aum catalog workspace=%d: %v", store.WorkspaceID, err)
			shopAumError(w, http.StatusServiceUnavailable, down)
			return
		}
		saved, seen := readCart(r, store.WorkspaceID)
		c := &shopAumTurn{
			r: r, ctx: r.Context(), db: db, store: store, base: "/shop/" + store.Slug,
			cur: currency.For(store.Currency), ordering: ordering && store.PickupLocationReady(), asking: ordering,
			saved: saved, seen: seen, details: map[int]repository.PublicProduct{},
			reply: shopAumReply{Kind: "answer"},
		}
		var plan shopaum.Plan
		if req.Do != nil {
			plan = c.button(catalog, *req.Do)
		} else {
			inCart := map[int]int{}
			for _, it := range saved {
				inCart[it.ID] = it.Quantity
			}
			plan = shopaum.Read(req.Text, catalog, shopaum.Talk{Shown: req.Talk.Shown, Quantity: req.Talk.Quantity,
				Verb: req.Talk.Verb, Last: req.Talk.Last}, inCart)
		}
		c.reply.Talk.Last = req.Talk.Last
		if err := c.run(plan); err != nil {
			log.Printf("shop aum workspace=%d: %v", store.WorkspaceID, err)
			shopAumError(w, http.StatusServiceUnavailable, down)
			return
		}
		// Only a change writes the cart. If its answer is lost on the way,
		// so is the change, and asking again can't add anything twice.
		if c.changed {
			if len(c.check.Items) == 0 {
				setCartCookie(w, r, store.Slug, "", -1)
			} else {
				setCartCookie(w, r, store.Slug, encodeCart(store.WorkspaceID, c.check.Items, c.check.Prices), cartLifetime)
			}
		}
		writeShopAum(w, http.StatusOK, c.reply)
	})
}

// shopAumTurn is one request being answered.
type shopAumTurn struct {
	ctx              context.Context
	db               repository.CommerceDB
	store            repository.Storefront
	base             string
	cur              currency.Currency
	ordering, asking bool
	saved            []cartQuantity
	seen             map[int]int64
	pickup           *pickupState
	r                *http.Request
	details          map[int]repository.PublicProduct
	check            cartCheck
	stale            []string // what the saved cart had that no longer holds
	changed          bool
	lines            []string
	reply            shopAumReply
}

func (c *shopAumTurn) say(format string, args ...any) {
	c.lines = append(c.lines, fmt.Sprintf(format, args...))
}

func (c *shopAumTurn) link(label, path string) {
	c.reply.Links = append(c.reply.Links, assistant.Link{Label: label, Href: c.base + path})
}

// button is a tap on a product's own button. An unknown product or verb is
// an item with nothing found.
func (c *shopAumTurn) button(catalog *shopaum.Catalog, do shopAumDo) shopaum.Plan {
	it := shopaum.Item{Verb: do.Verb, Asked: "that item", Quantity: do.Quantity}
	switch do.Verb {
	case shopaum.Add, shopaum.Set, shopaum.Remove:
	default:
		it.Verb = shopaum.Find
	}
	if p, ok := catalog.Product(do.Product); ok && do.Quantity >= 0 && (do.Quantity > 0 || it.Verb != shopaum.Add) {
		it.Product, it.Asked = p.ID, p.Name
	}
	return shopaum.Plan{Kind: shopaum.Items, Items: []shopaum.Item{it}}
}

func (c *shopAumTurn) run(plan shopaum.Plan) error {
	var err error
	if c.check, err = checkCart(c.ctx, c.db, c.store, c.saved, c.seen); err != nil {
		return err
	}
	c.stale = c.check.Notes
	switch plan.Kind {
	case shopaum.Items:
		if plan.Empty && len(c.saved) > 0 {
			c.check, c.changed = cartCheck{}, true
			c.say("I emptied your cart.")
		}
		if err := c.items(plan.Items); err != nil {
			return err
		}
		if c.changed {
			c.cartLine()
			if p := c.pickupNow(); c.ordering && !p.Open && p.Notice != "" {
				c.say("%s", p.Notice)
			}
			if len(c.check.Items) > 0 {
				c.link("Review cart", "/cart")
				c.link("Checkout", "/cart/checkout")
			}
		} else if plan.Checkout && len(c.check.Items) > 0 {
			c.link("Checkout", "/cart/checkout")
		}
		if plan.Checkout && len(c.check.Items) > 0 {
			c.say("Nothing is ordered until you confirm it at checkout.")
		}
	case shopaum.Cart:
		c.cart()
	case shopaum.Checkout:
		c.cart()
		if len(c.check.Lines) > 0 {
			if !c.ordering {
				c.say("This store isn't taking online orders yet.")
				break
			}
			p := c.pickupNow()
			if !p.Open {
				c.say("%s", p.Notice)
				break
			}
			c.reply.Links = nil
			c.say("Checkout is next. Nothing is ordered until you confirm it there. You pay at the store when you pick up.")
			c.link("Go to checkout", "/cart/checkout")
			c.link("Review cart", "/cart")
		}
	case shopaum.Empty:
		if len(c.saved) == 0 {
			c.say("Your cart is already empty.")
			break
		}
		c.check, c.changed = cartCheck{}, true
		c.say("Your cart is empty now.")
	case shopaum.Dismiss:
		c.say("Okay. Tell me what else you'd like.")
	case shopaum.OneByOne:
		c.say("That's more than I can do in one go, so I haven't changed anything. Tell me one thing at a time.")
	case shopaum.Refusal:
		c.say("Okay, I haven't changed your cart. To take something out, say “remove” and its name.")
	case shopaum.Pay:
		c.say("You pay the store when you pick up your order. Nothing is charged online.")
		c.contact("To ask which cards or benefits it takes, contact the store")
	case shopaum.Hours:
		c.hours(c.pickupNow())
	case shopaum.Where:
		if c.store.PickupAddress != "" {
			c.say("Pick up at %s: %s", c.store.DisplayName, strings.Join(strings.Fields(c.store.PickupAddress), " "))
			if c.store.ArrivalInstructions != "" {
				c.say("%s", c.store.ArrivalInstructions)
			}
		} else {
			c.say("The store hasn't published its address here.")
			c.contact("Contact the store")
		}
	case shopaum.Status:
		c.say("Orders are private, so I can't look one up here. The order page can email you the link to yours.")
		c.contact("To change or cancel an order, contact the store")
		c.link("Find my order", "/order")
	case shopaum.HowTo:
		if !c.ordering {
			c.say("This store isn't taking online orders yet, but I can find products and prices for you.")
			break
		}
		c.say("Tell me what you'd like, such as “add 2 coffees”, or choose items on the page. Then review your cart and place the order for pickup. You pay at the store when you pick it up.")
	default:
		c.say("Tell me what you'd like. I can find products and prices here, put them in your cart, change it and take you to checkout.")
	}
	c.reply.Message = strings.Join(c.lines, "\n")
	if c.reply.Message == "" {
		c.reply.Message = "I didn't catch that. Tell me the product and how many, such as “add 2 coffees”."
	}
	count := 0
	for _, l := range c.check.Lines {
		count += l.Quantity
	}
	c.reply.Cart = &shopAumCart{Count: count, Total: c.cur.Plain(c.check.Subtotal), Changed: c.changed}
	return nil
}

// pickupNow is whether pickup orders are taken now, read once.
func (c *shopAumTurn) pickupNow() pickupState {
	if c.pickup == nil {
		p := pickupFor(c.r, c.db, c.store)
		c.pickup = &p
	}
	return *c.pickup
}

func (c *shopAumTurn) contact(lead string) {
	var how []string
	if c.store.PublicPhone != "" {
		how = append(how, c.store.PublicPhone)
	}
	if c.store.ContactEmail != "" {
		how = append(how, c.store.ContactEmail)
	}
	if len(how) == 0 {
		c.say("%s.", lead)
		return
	}
	c.say("%s: %s", lead, strings.Join(how, " or "))
}

func (c *shopAumTurn) hours(p pickupState) {
	switch {
	case !c.ordering:
		c.say("This store isn't taking online orders yet.")
		c.contact("For its opening hours, contact the store")
		return
	case p.Open:
		c.say("Pickup orders are open now.")
	default:
		c.say("%s", p.Notice)
	}
	if len(p.Hours) > 0 {
		c.say("Pickup hours:\n%s", strings.Join(p.Hours, "\n"))
	}
	if p.Ready != "" {
		c.say("%s", p.Ready)
	}
}

func (c *shopAumTurn) cartLine() {
	count := 0
	for _, l := range c.check.Lines {
		count += l.Quantity
	}
	switch count {
	case 0:
		c.say("Your cart is empty.")
	case 1:
		c.say("Your cart: 1 item, %s.", c.cur.Plain(c.check.Subtotal))
	default:
		c.say("Your cart: %d items, %s.", count, c.cur.Plain(c.check.Subtotal))
	}
}

// cart lists what is in the cart, at today's prices.
func (c *shopAumTurn) cart() {
	for _, l := range c.check.Lines {
		c.say("%d × %s, %s", l.Quantity, cartLabel(l), c.cur.Plain(l.Total))
	}
	c.lines = append(c.lines, c.check.Notes...)
	c.cartLine()
	if len(c.check.Lines) > 0 {
		c.link("Review cart", "/cart")
		c.link("Checkout", "/cart/checkout")
	}
}

// product reads one product as the store shows it now.
func (c *shopAumTurn) product(id int) (repository.PublicProduct, bool, error) {
	if p, ok := c.details[id]; ok {
		return p, true, nil
	}
	p, err := repository.PublicProductByID(c.ctx, c.db, c.store, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, false, nil // taken down since the catalog was read
	}
	if err != nil {
		return p, false, err
	}
	c.details[id] = p
	return p, true, nil
}

func shopAumName(p repository.PublicProduct) string {
	return cartLabel(cartLine{Name: p.Name, Variant: p.Variant})
}

func (c *shopAumTurn) price(p repository.PublicProduct) string {
	if p.PriceCents == 0 && p.Inquiry {
		return "Price on request"
	}
	return c.cur.Plain(p.PriceCents)
}

// canAdd is stricter than the cart: checkout takes pickup items only.
func (c *shopAumTurn) canAdd(p repository.PublicProduct) bool {
	return c.ordering && p.InStock && p.Pickup
}

// why says what keeps a product out of a cart, as the store page does.
func (c *shopAumTurn) why(p repository.PublicProduct) string {
	switch {
	case c.canAdd(p):
		return "Available"
	case !p.Pickup && p.Inquiry:
		return "Ask the store for a quote"
	case !p.Pickup:
		return "Not sold for pickup"
	case !c.ordering:
		return "Online orders are off"
	case p.NotCounted:
		return "Not available online yet"
	default:
		return "Sold out"
	}
}

// show adds product cards and returns the IDs shown. verb and qty are what
// their buttons do.
func (c *shopAumTurn) show(ids []int, verb shopaum.Verb, qty int) ([]int, error) {
	if verb == shopaum.Find {
		verb = shopaum.Add
	}
	var shown []int
	for _, id := range ids {
		if len(c.reply.Products) >= maxShopAumCards {
			break
		}
		p, ok, err := c.product(id)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		card := shopAumCard{Name: shopAumName(p), Price: c.price(p), Note: c.why(p), Href: c.base + "/p/" + strconv.Itoa(id)}
		if p.PhotoVersion != 0 {
			card.Photo = c.base + "/photo/" + strconv.Itoa(id) + "?v=" + strconv.FormatInt(p.PhotoVersion, 10)
		}
		if c.asking && !c.canAdd(p) && p.Inquiry {
			card.Href = c.base + "/ask?product=" + strconv.Itoa(id)
		}
		if verb != shopaum.Add || c.canAdd(p) && qty <= 100 {
			card.Do = &shopAumDo{Verb: verb, Product: id, Quantity: qty}
		}
		c.reply.Products = append(c.reply.Products, card)
		shown = append(shown, id)
	}
	return shown, nil
}

// offer remembers a question for the next message. The first one asked
// stays, so "the second one" answers it.
func (c *shopAumTurn) offer(ids []int, verb shopaum.Verb, qty int) {
	if len(c.reply.Talk.Shown) > 0 || len(ids) == 0 {
		return
	}
	if verb == shopaum.Find {
		verb = shopaum.Add
	}
	c.reply.Talk.Shown, c.reply.Talk.Verb, c.reply.Talk.Quantity = ids, verb, qty
}

func (c *shopAumTurn) items(items []shopaum.Item) error {
	for _, it := range items {
		var err error
		switch {
		case it.Verb == shopaum.Add && it.Quantity > 100:
			c.say("One cart holds up to 100 of each item, so I didn't add “%s”.", it.Asked)
		case it.NoCount && it.Verb == shopaum.Remove:
			c.say("How many should I take out? Tell me a number from 1 to 100, or “remove” and the name for all of it. Nothing was changed.")
		case it.NoCount && it.Verb == shopaum.Add:
			c.say("How many “%s” would you like? Tell me a number from 1 to 100. Nothing was added.", strings.TrimLeft(it.Asked, "-−0123456789 "))
		case it.Product != 0 && it.Verb != shopaum.Find:
			err = c.change(it)
		case it.Product != 0:
			err = c.tell(it)
		case len(it.Choices) > 0:
			err = c.choose(it)
		default:
			err = c.missing(it)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (c *shopAumTurn) tell(it shopaum.Item) error {
	p, ok, err := c.product(it.Product)
	if err != nil {
		return err
	}
	if !ok {
		return c.missing(it)
	}
	c.reply.Talk.Last = p.ID
	ids := it.Choices
	if len(ids) == 0 {
		ids = []int{p.ID}
	}
	if !c.canAdd(p) {
		return c.unavailable(it, p)
	}
	if pickup := c.pickupNow(); pickup.Open {
		c.say("%s is %s and can be ordered now.", shopAumName(p), c.price(p))
	} else {
		c.say("%s is %s. %s", shopAumName(p), c.price(p), pickup.Notice)
	}
	if _, err := c.show(ids, shopaum.Add, it.Quantity); err != nil {
		return err
	}
	c.offer([]int{p.ID}, shopaum.Add, it.Quantity)
	return nil
}

func (c *shopAumTurn) choose(it shopaum.Item) error {
	switch {
	case it.Asked == "":
		c.say("Which one would you like?")
	case it.Verb == shopaum.Remove || it.Verb == shopaum.Set:
		c.say("More than one item in your cart fits “%s”. Which one?", it.Asked)
	case it.Verb == shopaum.Add && len(it.Choices) == 1:
		c.say("Is this what you mean by “%s”?", it.Asked)
	case it.Verb == shopaum.Add:
		c.say("Which “%s” would you like?", it.Asked)
	default:
		c.say("Here is what I found for “%s”.", it.Asked)
	}
	shown, err := c.show(it.Choices, it.Verb, it.Quantity)
	if err != nil {
		return err
	}
	c.offer(shown, it.Verb, it.Quantity)
	if it.More && it.Search != "" {
		c.link("See all results", "?q="+url.QueryEscape(it.Search))
	}
	return nil
}

func (c *shopAumTurn) missing(it shopaum.Item) error {
	if it.Verb == shopaum.Remove || it.Verb == shopaum.Set {
		c.say("I don't see “%s” in your cart.", it.Asked)
		return nil
	}
	if it.Asked == "" {
		return nil
	}
	if domain.LooksAgeRestricted(it.Asked, "", "") != "" {
		c.say("Age-restricted products, like “%s”, can't be ordered here.", it.Asked)
		return nil
	}
	c.say("I couldn't find “%s” in this store.", it.Asked)
	return c.instead(it)
}

func (c *shopAumTurn) instead(it shopaum.Item) error {
	if len(it.Instead) == 0 || !c.ordering {
		return nil
	}
	var ids []int
	for _, id := range it.Instead {
		p, ok, err := c.product(id)
		if err != nil {
			return err
		}
		if ok && c.canAdd(p) {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	c.say("You can order this instead:")
	shown, err := c.show(ids, shopaum.Add, max(it.Quantity, 1))
	if err != nil {
		return err
	}
	c.offer(shown, shopaum.Add, max(it.Quantity, 1))
	return nil
}

func (c *shopAumTurn) unavailable(it shopaum.Item, p repository.PublicProduct) error {
	name := shopAumName(p)
	switch {
	case !p.Pickup && p.Inquiry:
		c.say("%s (%s) is by request: ask the store for a quote.", name, c.price(p))
	case !p.Pickup:
		c.say("%s is %s. The store shows it here but doesn't take pickup orders for it.", name, c.price(p))
	case !c.ordering:
		c.say("%s is %s. This store isn't taking online orders yet.", name, c.price(p))
	case p.NotCounted:
		c.say("%s is %s, but the store hasn't made it available to order online yet.", name, c.price(p))
	default:
		c.say("%s is sold out right now.", name)
	}
	if _, err := c.show([]int{p.ID}, shopaum.Add, max(it.Quantity, 1)); err != nil {
		return err
	}
	return c.instead(it)
}

// with is the cart with one product's line replaced by line's, or dropped
// when line is empty.
func (c cartCheck) with(id int, line cartCheck) cartCheck {
	out := cartCheck{Prices: map[int]int64{}, Changed: true}
	for i, l := range c.Lines {
		if l.ID != id {
			out.Lines, out.Items = append(out.Lines, l), append(out.Items, c.Items[i])
		}
	}
	out.Lines, out.Items = append(out.Lines, line.Lines...), append(out.Items, line.Items...)
	for _, l := range out.Lines {
		out.Subtotal += l.Total
		out.Prices[l.ID] = l.Price
	}
	return out
}

// change does what was asked to one line of the cart, or says why not. The
// cart's own check decides; a refused change leaves the cart as it was.
func (c *shopAumTurn) change(it shopaum.Item) error {
	p, ok, err := c.product(it.Product)
	if err != nil {
		return err
	}
	held := 0
	for _, l := range c.check.Items {
		if l.ID == it.Product {
			held = l.Quantity
		}
	}
	want := it.Quantity
	switch it.Verb {
	case shopaum.Add:
		want = held + it.Quantity
	case shopaum.Remove:
		if want == 0 || want > held {
			want = held
		}
		want = held - want
	}
	if it.Verb == shopaum.Remove && held == 0 {
		return c.missing(it)
	}
	if want > held {
		if !ok {
			return c.missing(it)
		}
		if !c.canAdd(p) {
			return c.unavailable(it, p)
		}
		if want > 100 {
			c.say("One cart holds up to 100 of each item, so I didn't add any more %s.", shopAumName(p))
			return nil
		}
	}
	name := it.Asked
	if ok {
		name = shopAumName(p)
	}
	c.reply.Talk.Last = it.Product
	if want == held {
		c.say("You already have %d %s in your cart.", held, name)
		return nil
	}
	if held == 0 && len(c.check.Items) >= 50 {
		c.say("One cart holds up to 50 different items, so I didn't add %s.", name)
		return nil
	}
	// The cart's own check, for the line that changes; the rest was checked
	// when this turn began.
	line := cartCheck{}
	if want > 0 {
		if line, err = checkCart(c.ctx, c.db, c.store, []cartQuantity{{ID: it.Product, Quantity: want}}, nil); err != nil {
			return err
		}
		is, bad := line.Issues[it.Product]
		if bad && is.Over && want > held {
			c.say("The store doesn't have that many %s right now. Try a smaller quantity.", name)
			return nil
		}
		if bad && !is.Over {
			return c.missing(it)
		}
	}
	first := !c.changed
	c.changed = true
	c.check = c.check.with(it.Product, line)
	switch {
	case want == 0:
		c.say("I took %s out of your cart.", name)
	case it.Verb == shopaum.Add:
		c.say("Added %d %s to your cart, %s each.", it.Quantity, name, c.cur.Plain(c.check.Prices[it.Product]))
	default:
		c.say("Your cart now has %d %s.", want, name)
	}
	// What else changed in the cart since it was saved, said once.
	if first {
		for _, n := range c.stale {
			if !strings.HasPrefix(n, name+": ") { // about the quantity just changed
				c.say("%s", n)
			}
		}
	}
	return nil
}
