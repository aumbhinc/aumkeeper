package handlers

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	moneyfmt "aumkeeper/internal/money"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// BulkPriceHandler changes many prices at once (#1712):
//
//	GET  /products/prices             choose products and how to change them
//	POST /products/prices/check       work out every new price; saves none
//	GET  /products/prices/{id}        every price before and after
//	POST /products/prices/{id}/apply  save them
//	POST /products/prices/{id}/undo   put the old prices back
//
// Owners and admins only: the page shows what products cost.
type BulkPriceHandler struct {
	Renderer *render.Renderer
	Repo     *repository.BulkPriceRepository
	Location *time.Location
}

const (
	bulkPricePath  = "/products/prices"
	bulkPriceStaff = "Only an owner or administrator can change many prices at once."
)

func NewBulkPriceHandler(r *render.Renderer, repo *repository.BulkPriceRepository, loc *time.Location) *BulkPriceHandler {
	return &BulkPriceHandler{Renderer: r, Repo: repo, Location: loc}
}

// Register adds the routes, each wrapped (sign-in) by wrap.
func (h *BulkPriceHandler) Register(mux Router, wrap func(http.Handler) http.Handler) {
	mux.Handle("GET /products/prices", wrap(h))
	mux.Handle("POST /products/prices/check", wrap(h))
	mux.Handle("GET /products/prices/{id}", wrap(h))
	mux.Handle("POST /products/prices/{id}/apply", wrap(h))
	mux.Handle("POST /products/prices/{id}/undo", wrap(h))
}

func (h *BulkPriceHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	acct, ok := AccountFrom(r.Context())
	if !ok || !acct.CanManageTeam() || acct.IsStore() {
		http.Error(w, bulkPriceStaff, http.StatusForbidden)
		return
	}
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, 256<<10)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Invalid form submission.", http.StatusBadRequest)
			return
		}
	}
	if r.PathValue("id") == "" {
		if r.Method == http.MethodPost {
			h.check(w, r, acct)
		} else {
			h.choose(w, r, acct, r.URL.Query(), nil, "")
		}
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	ws, cur := acct.Workspace, businessCurrency(r)
	switch {
	case r.Method != http.MethodPost:
		h.show(w, r, acct, id, http.StatusOK, "")
	case strings.HasSuffix(r.URL.Path, "/undo"):
		h.finish(w, r, acct, id, h.Repo.Undo(r.Context(), ws.ID, id, cur, acct.User))
	default:
		h.finish(w, r, acct, id, h.Repo.Apply(r.Context(), ws.ID, id, r.PostFormValue("below_cost"), ws.SaleTax, cur, acct.User))
	}
}

func (h *BulkPriceHandler) render(w http.ResponseWriter, r *http.Request, status int, v render.BulkPriceView) {
	h.Renderer.RenderStatus(w, status, "bulkprice", &render.RenderData{
		Title: "Change many prices", Page: "products", Account: accountFor(r), BulkPrice: v,
	})
}

var groupedAmount = regexp.MustCompile(`^[1-9]\d{0,2}(,\d{2,3})*,\d{3}(\.\d+)?$`)

// typedPercent reads "5" or "2.5%" exactly, in hundredths of a percent.
func typedPercent(s string) (int64, bool) {
	s = strings.TrimSpace(s)
	if strings.Contains(s, "$") {
		return 0, false
	}
	return typedHundredths(strings.TrimSpace(strings.TrimSuffix(s, "%")))
}

// typedAmount reads "0.25", "$1,250.00" or "Rs 40" exactly, in cents.
func typedAmount(s string, cur currency.Currency) (int64, bool) {
	return typedHundredths(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(s), strings.TrimSpace(cur.Symbol))))
}

// typedHundredths reads a plain number. A comma that is not between
// thousands is refused, never read as a decimal point or left out.
func typedHundredths(s string) (int64, bool) {
	if strings.Contains(s, ",") {
		if !groupedAmount.MatchString(s) {
			return 0, false
		}
		s = strings.ReplaceAll(s, ",", "")
	}
	if strings.HasPrefix(s, ".") {
		s = "0" + s
	}
	if strings.Contains(s, "$") { // Parse would drop it, also for rupees
		return 0, false
	}
	c, err := moneyfmt.Parse(s)
	return int64(c), err == nil
}

// priceChangeFrom reads the change from the form.
func priceChangeFrom(q url.Values, cur currency.Currency) (domain.PriceChange, error) {
	c := domain.PriceChange{Price: q.Get("price"), Action: q.Get("action"), End: q.Get("end")}
	var n int64
	var ok bool
	what := ""
	switch c.Action {
	case domain.PriceByPercent:
		n, ok = typedPercent(q.Get("percent"))
		what = "Enter a percent such as 5 or 2.5."
	case domain.PriceByAmount:
		n, ok = typedAmount(q.Get("amount"), cur)
		what = "Enter an amount such as 0.25."
	case domain.PriceToMargin:
		n, ok = typedPercent(q.Get("margin"))
		what = "Enter a margin such as 30 or 32.5."
	case domain.PriceToShelf:
		c.End = domain.EndAny
		return c, c.Check()
	default:
		return c, c.Check()
	}
	if !ok {
		return c, domain.BulkInputError(what)
	}
	if q.Get("way") == "down" && c.Action != domain.PriceToMargin {
		n = -n
	}
	c.Amount = n
	return c, c.Check()
}

// priceFilter reads the search from a page address or a form. A margin that
// can't be read is refused: left out, "all" would mean every product.
func priceFilter(q url.Values) (repository.PriceFilter, error) {
	cut := func(s string) string {
		s = strings.ReplaceAll(strings.ToValidUTF8(strings.TrimSpace(s), ""), "\x00", "")
		if len(s) > 200 {
			s = strings.ToValidUTF8(s[:200], "")
		}
		return s
	}
	f := repository.PriceFilter{Search: cut(q.Get("q")), Category: cut(q.Get("category"))}
	if s := strings.TrimSpace(q.Get("under")); s != "" {
		n, ok := typedPercent(s)
		if !ok || n <= 0 || n > 10000 {
			return f, domain.BulkInputError("To search by margin, enter a percent up to 100, such as 20.")
		}
		f.Under = n
	}
	return f, nil
}

// percentText is hundredths of a percent as an owner writes it: "32.5".
func percentText(n int64) string {
	s := strconv.FormatFloat(float64(n)/100, 'f', 2, 64)
	return strings.TrimSuffix(strings.TrimRight(s, "0"), ".")
}

func marginText(price, cost int64, tax domain.SaleTax) string {
	m, ok := domain.PriceMargin(price, cost, tax)
	if !ok {
		return ""
	}
	return strings.Replace(percentText(m), "-", "−", 1) + "%"
}

func productCount(n int) string {
	if n == 1 {
		return "1 product"
	}
	return strconv.Itoa(n) + " products"
}

func bulkOptionLabel(list []domain.BulkOption, v string) string {
	if i := slices.IndexFunc(list, func(o domain.BulkOption) bool { return o.Value == v }); i >= 0 {
		return list[i].Label
	}
	return ""
}

// choose shows the products. problem and ticked bring back a form that could
// not be used, with what was typed in q.
func (h *BulkPriceHandler) choose(w http.ResponseWriter, r *http.Request, acct domain.Account, q url.Values, ticked map[int64]bool, problem string) {
	price := q.Get("price")
	if bulkOptionLabel(domain.PriceKinds, price) == "" {
		price = domain.PriceShelf
	}
	by, err := priceFilter(q)
	if err != nil {
		problem = err.Error()
	}
	link := func(price string, page int) string {
		v := url.Values{"price": {price}}
		for key, s := range map[string]string{"q": by.Search, "category": by.Category} {
			if s != "" {
				v.Set(key, s)
			}
		}
		if by.Under > 0 {
			v.Set("under", percentText(by.Under))
		}
		if page > 1 {
			v.Set("page", strconv.Itoa(page))
		}
		return bulkPricePath + "?" + v.Encode()
	}
	ctx, ws, cur := r.Context(), acct.Workspace, businessCurrency(r)
	unread := err != nil
	products, err := h.Repo.Rows(ctx, ws.ID, price, by, nil, ws.SaleTax)
	if err != nil {
		h.broken(w, "list", err)
		return
	}
	categories, err := h.Repo.Categories(ctx, ws.ID)
	if err != nil {
		h.broken(w, "categories", err)
		return
	}
	recent, err := h.Repo.Recent(ctx, ws.ID, bulkEditPast)
	if err != nil {
		h.broken(w, "recent", err)
		return
	}
	page, _ := strconv.Atoi(q.Get("page"))
	page = min(max(page, 1), max(len(products)-1, 0)/bulkEditPage+1)
	v := render.BulkPriceView{
		Problem: problem, Kind: price, KindLabel: bulkOptionLabel(domain.PriceKinds, price),
		Action: q.Get("action"), Way: q.Get("way"), Percent: q.Get("percent"), Amount: q.Get("amount"), Margin: q.Get("margin"), End: q.Get("end"),
		Page: page, Search: by.Search, Category: by.Category, Categories: categories, All: q.Get("scope") == "all",
		Narrowed: by != (repository.PriceFilter{}), Total: len(products), CountText: productCount(len(products)), Symbol: strings.TrimSpace(cur.Symbol),
	}
	if unread {
		v.Under = q.Get("under") // sent back with the form, and refused again
	} else if by.Under > 0 {
		v.Under = percentText(by.Under)
	}
	for _, o := range domain.PriceKinds {
		v.Kinds = append(v.Kinds, render.BulkEditTab{Key: o.Value, Label: o.Label, URL: link(o.Value, 1), Current: o.Value == price})
	}
	for _, o := range domain.PriceEnds {
		v.Ends = append(v.Ends, render.BulkEditOption{Value: o.Value, Label: o.Label})
	}
	first := (page - 1) * bulkEditPage
	shown := products[min(first, len(products)):min(first+bulkEditPage, len(products))]
	if len(shown) > 0 {
		v.First, v.Last = first+1, first+len(shown)
	}
	if page > 1 {
		v.PrevURL = link(price, page-1)
	}
	if v.Last > 0 && v.Last < v.Total {
		v.NextURL = link(price, page+1)
	}
	for _, p := range shown {
		row := render.BulkPriceRow{ID: p.ID, Name: p.Name, Price: "No price yet", Checked: ticked[p.ID],
			Margin: marginText(p.Price, p.Cost, p.Tax), BelowCost: domain.PriceBelowCost(p.Price, p.Cost, p.Tax)}
		if p.Price > 0 {
			row.Price = cur.Cents(p.Price)
		}
		if p.Cost > 0 {
			row.Cost = cur.Cents(p.Cost)
		}
		v.Rows = append(v.Rows, row)
	}
	loc := config.BusinessLocation(ctx, h.Location)
	for _, e := range recent {
		c, ok := domain.PriceChangeOf(e.Field, e.Change.Value)
		if !ok {
			continue
		}
		text := priceSentence(c, cur) + ": " + productCount(e.Applied)
		if e.Status == domain.BulkUndone {
			text += ", undone"
		}
		when := e.CreatedAt.In(loc).Format("Jan 2, 3:04 PM")
		if e.By != "" {
			when += " · " + e.By
		}
		v.Recent = append(v.Recent, render.BulkEditPast{URL: bulkPricePath + "/" + strconv.FormatInt(e.ID, 10), Text: text, When: when})
	}
	status := http.StatusOK
	if problem != "" {
		status = http.StatusUnprocessableEntity
	}
	h.render(w, r, status, v)
}

func (h *BulkPriceHandler) check(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	ticked, ids := map[int64]bool{}, []int64{}
	for _, s := range r.PostForm["id"] {
		if id, err := strconv.ParseInt(s, 10, 64); err == nil && id > 0 && !ticked[id] {
			ticked[id] = true
			ids = append(ids, id)
		}
	}
	if r.PostFormValue("scope") == "all" {
		ids = nil // everything that matches, worked out on the server
	}
	ws := acct.Workspace
	change, err := priceChangeFrom(r.PostForm, businessCurrency(r))
	var by repository.PriceFilter
	if err == nil {
		by, err = priceFilter(r.PostForm)
	}
	var id int64
	if err == nil {
		id, err = h.Repo.Prepare(r.Context(), ws.ID, change, by, ids, ws.SaleTax, acct.User)
	}
	var input domain.BulkInputError
	switch {
	case errors.As(err, &input):
		h.choose(w, r, acct, r.PostForm, ticked, input.Error())
	case errors.Is(err, repository.ErrNotManager):
		http.Error(w, bulkPriceStaff, http.StatusForbidden)
	case err != nil:
		h.broken(w, "prepare", err)
	default:
		http.Redirect(w, r, bulkPricePath+"/"+strconv.FormatInt(id, 10), http.StatusSeeOther)
	}
}

// finish answers an apply or undo.
func (h *BulkPriceHandler) finish(w http.ResponseWriter, r *http.Request, acct domain.Account, id int64, err error) {
	var losing *repository.ErrPricesBelowCost
	switch {
	case err == nil:
		http.Redirect(w, r, bulkPricePath+"/"+strconv.FormatInt(id, 10), http.StatusSeeOther)
	case errors.As(err, &losing):
		h.show(w, r, acct, id, http.StatusConflict, "Nothing was changed. "+belowCostCount(losing.Count)+" Tick the box to save them anyway.")
	case errors.Is(err, repository.ErrPricesAllMoved):
		h.show(w, r, acct, id, http.StatusConflict, "Nothing was put back: every price has changed since, or its product was archived or deleted. If a newer change set the prices, undo that one first.")
	case errors.Is(err, repository.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, repository.ErrNotManager):
		http.Error(w, bulkPriceStaff, http.StatusForbidden)
	case errors.Is(err, domain.ErrBulkExpired), errors.Is(err, domain.ErrBulkNotReady):
		h.show(w, r, acct, id, http.StatusConflict, "Nothing was changed.")
	default:
		log.Println("❌ bulk price write:", err)
		h.show(w, r, acct, id, http.StatusInternalServerError, "Something went wrong, and nothing was changed. Try again.")
	}
}

func belowCostCount(n int) string {
	if n == 1 {
		return "1 new price is below what you pay, so every sale loses money."
	}
	return strconv.Itoa(n) + " new prices are below what you pay, so every sale loses money."
}

func (h *BulkPriceHandler) broken(w http.ResponseWriter, what string, err error) {
	log.Printf("❌ bulk price %s: %v", what, err)
	http.Error(w, "Something went wrong. Nothing was changed. Please try again.", http.StatusInternalServerError)
}

// priceSentence says what a change does: "Price up 5%, ends in 99".
func priceSentence(c domain.PriceChange, cur currency.Currency) string {
	label := bulkOptionLabel(domain.PriceKinds, c.Price)
	way, n := "up", c.Amount
	if n < 0 {
		way, n = "down", -n
	}
	var s string
	switch c.Action {
	case domain.PriceByPercent:
		s = fmt.Sprintf("%s %s %s%%", label, way, percentText(n))
	case domain.PriceByAmount:
		s = fmt.Sprintf("%s %s %s", label, way, cur.Cents(n))
	case domain.PriceToMargin:
		s = fmt.Sprintf("%s for a margin of %s%%", label, percentText(n))
	default:
		return label + " the same as the price"
	}
	return s + map[string]string{domain.EndNine: ", ending in 9", domain.End99: ", ending in 99", domain.EndWhole: ", in whole amounts"}[c.End]
}

var priceLeftReasons = map[string]string{
	domain.PriceLeftNoCost:  "No cost on file, so no margin can be worked out",
	domain.PriceLeftNoPrice: "No price yet",
	domain.PriceLeftRange:   "The new price would be zero, or too high",
}

// show is one change: the check before it is saved, or its result.
func (h *BulkPriceHandler) show(w http.ResponseWriter, r *http.Request, acct domain.Account, id int64, status int, problem string) {
	cur := businessCurrency(r)
	e, err := h.Repo.Get(r.Context(), acct.Workspace.ID, id, acct.Workspace.SaleTax)
	if errors.Is(err, repository.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		h.broken(w, "show", err)
		return
	}
	v := render.BulkPriceView{Problem: problem, Stage: e.Status, ID: e.ID, Kind: e.Field, Summary: priceSentence(e.Prices, cur)}
	count := map[string]int{}
	left, big, uncosted, moved := map[string]int{}, 0, 0, 0
	losing := e.BelowCost()
	v.BelowCost, v.Agreed = len(losing), domain.PricesAgreed(losing)
	for _, l := range e.Lines {
		if l.Left != "" {
			left[l.Left]++
			continue
		}
		count[l.State]++
		if l.State != domain.BulkChangePrepared {
			continue
		}
		if l.Moved {
			moved++
			continue
		}
		if l.Big() {
			big++
		}
		if l.Cost <= 0 {
			uncosted++
		}
	}
	fact := func(n int, text string) {
		if n > 0 {
			v.Facts = append(v.Facts, productCount(n)+" "+text)
		}
	}
	planned := count[domain.BulkChangePrepared] - moved
	switch e.Status {
	case domain.BulkPrepared:
		v.Heading = "Check the new prices"
		fact(planned, "will change")
		fact(v.BelowCost, "would sell below cost")
		fact(big, "would change by more than half")
		fact(uncosted, "with no cost on file, so check yourself that the price earns money")
		for _, why := range []string{domain.PriceLeftNoCost, domain.PriceLeftNoPrice, domain.PriceLeftRange} {
			fact(left[why], "left out: "+strings.ToLower(priceLeftReasons[why][:1])+priceLeftReasons[why][1:])
		}
		fact(moved, "left alone: the price has changed since you started, or the product is gone")
		fact(e.Selected-len(e.Lines), "kept at the same price")
		expired := e.Expired(time.Now())
		v.CanApply = planned > 0 && !expired
		v.ApplyLabel = "Change " + strconv.Itoa(planned) + " prices"
		if planned == 1 {
			v.ApplyLabel = "Change 1 price"
		}
		switch {
		case expired:
			v.Note = "This was prepared more than a day ago, so it can't be used any more. Choose the products again."
		case planned == 0:
			v.Note = "There is nothing to change."
		default:
			v.Note = "Nothing has been changed yet. Orders and invoices already made keep their prices, and so do packs and quantity prices."
		}
	case domain.BulkApplied:
		v.Heading = "Done"
		fact(count[domain.BulkChangeApplied], "changed")
		fact(count[domain.BulkChangeLeft], "left alone, because the price had changed or the product was gone")
		v.CanUndo = count[domain.BulkChangeApplied] > 0
	case domain.BulkUndone:
		v.Heading = "Undone"
		fact(count[domain.BulkChangeUndone], "back to the old price")
		fact(count[domain.BulkChangeUndoLeft], "left alone, because the price had changed since, or the product was archived or deleted")
	}
	if e.Online > 0 && e.Status != domain.BulkUndone {
		fact(e.Online, "sold online at a separate price, which stays as it is")
		if e.Status == domain.BulkApplied {
			v.OnlineURL = bulkPricePath + "?price=" + domain.PriceOnline + "&action=" + domain.PriceToShelf
		}
	}
	if e.Status != domain.BulkUndone {
		fact(e.Wholesale, "with a wholesale price above the new price: check the wholesale price too")
	}
	word := map[string]string{
		domain.BulkChangeApplied: "Changed", domain.BulkChangeLeft: "Left alone",
		domain.BulkChangeUndone: "Old price is back", domain.BulkChangeUndoLeft: "Left alone",
	}
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	page = min(max(page, 1), max(len(e.Lines)-1, 0)/bulkEditLines+1)
	first := (page - 1) * bulkEditLines
	shown := e.Lines[first:min(first+bulkEditLines, len(e.Lines))]
	v.First, v.Last, v.Total = first+1, first+len(shown), len(e.Lines)
	link := func(page int) string { return fmt.Sprintf("%s/%d?page=%d", bulkPricePath, e.ID, page) }
	if page > 1 {
		v.PrevURL = link(page - 1)
	}
	if v.Last < v.Total {
		v.NextURL = link(page + 1)
	}
	for _, l := range shown {
		line := render.BulkPriceLine{Name: l.Name, Before: cur.Cents(l.Before), State: word[l.State]}
		if l.Left != "" {
			line.State, line.Warning = "Left out", priceLeftReasons[l.Left]
			v.Lines = append(v.Lines, line)
			continue
		}
		line.After, line.Margin = cur.Cents(l.After), marginText(l.After, l.Cost, l.Tax)
		switch {
		case l.Moved:
			line.Warning = "The price has changed since, so it stays as it is"
		case l.BelowCost():
			line.Warning = "Below cost: you pay " + cur.Cents(l.Cost)
		case l.Big():
			line.Warning = "Changes by more than half"
		case l.Before == 0:
			line.Warning = "Had no price"
		}
		v.Lines = append(v.Lines, line)
	}
	h.render(w, r, status, v)
}
