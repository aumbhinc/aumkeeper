package handlers

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/advice"
	"aumkeeper/internal/currency"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5/pgxpool"
)

// PurchasePlanPath is the buying plan (#1730).
const PurchasePlanPath = "/purchasing/plan"

const (
	planLines    = 200 // products on the page, and lines an order may have
	planMaxUnits = 1_000_000
)

func init() {
	purchasingNotices["planned"] = "Draft orders saved, one for each supplier. Nothing is on order until you approve them."
}

// PurchasePlanHandler shows what to order now from the sales pace, with each
// supplier's last price, and makes draft orders of it:
//
//	GET  /purchasing/plan   the plan
//	POST /purchasing/plan   action=costs  the same page with the costs worked out again
//	                        action=draft  one draft order for each supplier
//
// Owners and admins only. Nothing is ordered until a draft is approved.
type PurchasePlanHandler struct {
	Renderer *render.Renderer
	Pool     *pgxpool.Pool
	Now      func() time.Time
}

func NewPurchasePlanHandler(r *render.Renderer, pool *pgxpool.Pool) *PurchasePlanHandler {
	return &PurchasePlanHandler{Renderer: r, Pool: pool, Now: time.Now}
}

// Register adds the routes, each wrapped (sign-in) by wrap.
func (h *PurchasePlanHandler) Register(mux Router, wrap func(http.Handler) http.Handler) {
	mux.Handle("GET "+PurchasePlanPath, wrap(h))
	mux.Handle("POST "+PurchasePlanPath, wrap(h))
}

// buyPlanRow is one line with what the form says about it.
type buyPlanRow struct {
	advice.BuyLine
	typed    string
	units    int64
	supplier int64
	picked   bool
	problem  string
}

// buyPlan is everything the page and the orders are made from.
type buyPlan struct {
	facts     *advice.Facts
	rows      []buyPlanRow
	more      int
	unjudged  int
	suppliers []repository.Supplier
	other     int64
}

func (h *PurchasePlanHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	acct, ok := AccountFrom(r.Context())
	if !ok || acct.Workspace == nil || !acct.CanManageTeam() || acct.IsStore() {
		http.Error(w, "Only the workspace owner or an admin can plan purchases.", http.StatusForbidden)
		return
	}
	if h.Pool == nil {
		http.Error(w, "Purchasing is unavailable right now. Please try again.", http.StatusServiceUnavailable)
		return
	}
	post := r.Method == http.MethodPost
	if post {
		r.Body = http.MaxBytesReader(w, r.Body, 256<<10)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Invalid form submission.", http.StatusBadRequest)
			return
		}
		// A form that already made its orders goes to them, whatever it says now.
		if done, err := repository.PurchaseOrdersOfForm(r.Context(), h.Pool, acct.Workspace.ID, poFormKey(r)); err != nil {
			h.unavailable(w, "find orders", err)
			return
		} else if len(done) > 0 {
			planDone(w, r, done)
			return
		}
	}
	p, err := h.load(r, acct.User.ID)
	if errors.Is(err, repository.ErrNotManager) {
		http.Error(w, "Only the workspace owner or an admin can plan purchases.", http.StatusForbidden)
		return
	}
	if err != nil {
		h.unavailable(w, "plan", err)
		return
	}
	if !post {
		h.show(w, r, http.StatusOK, newFormToken(), p, "")
		return
	}
	token := poFormKey(r)
	if token == "" {
		token = newFormToken()
	}
	changed, problem := p.read(r)
	switch {
	case changed:
		h.show(w, r, http.StatusConflict, token, p, "What is on order, or what is needed, has changed since this page was opened. Nothing was saved. Check the plan again.")
	case problem != "":
		h.show(w, r, http.StatusUnprocessableEntity, token, p, problem)
	case r.PostFormValue("action") != "draft":
		h.show(w, r, http.StatusOK, token, p, "")
	default:
		orders, err := repository.CreatePurchaseOrders(r.Context(), h.Pool, acct.Workspace.ID, p.orders(token), acct.User)
		switch {
		case errors.Is(err, repository.ErrNotManager):
			http.Error(w, "Only the workspace owner or an admin can plan purchases.", http.StatusForbidden)
		case errors.Is(err, repository.ErrPOProduct), errors.Is(err, repository.ErrSupplierArchived), errors.Is(err, repository.ErrNotFound):
			h.show(w, r, http.StatusConflict, token, p, "A product or supplier in this plan was just removed. Nothing was saved. Open the plan again.")
		case errors.Is(err, repository.ErrPOLines):
			h.show(w, r, http.StatusUnprocessableEntity, token, p, "One of these orders is too large to save. Lower the quantities and try again.")
		case err != nil:
			log.Println("❌ Purchasing plan orders:", err)
			h.show(w, r, http.StatusInternalServerError, token, p, "The orders could not be saved. Please try again.")
		default:
			var ids []int64
			for _, o := range orders {
				ids = append(ids, o.ID)
			}
			planDone(w, r, ids)
		}
	}
}

// planDone goes to the one order made, or to the list.
func planDone(w http.ResponseWriter, r *http.Request, ids []int64) {
	to := PurchasingPath + "?done=planned"
	if len(ids) == 1 {
		to = fmt.Sprintf("%s/orders/%d?done=created", PurchasingPath, ids[0])
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

func (h *PurchasePlanHandler) unavailable(w http.ResponseWriter, what string, err error) {
	log.Printf("❌ Purchasing %s: %v", what, err)
	http.Error(w, "Purchasing is unavailable right now. Please try again.", http.StatusInternalServerError)
}

// load works out the plan as it is now, with the suggested quantities and
// suppliers filled in.
func (h *PurchasePlanHandler) load(r *http.Request, userID int) (*buyPlan, error) {
	ctx, ws := r.Context(), workspaceID(r)
	f, err := repository.NewAdviceRepository(h.Pool).Buying(ctx, ws, userID, h.Now())
	if err != nil {
		return nil, err
	}
	p := &buyPlan{facts: f}
	if p.suppliers, err = repository.ListSuppliers(ctx, h.Pool, ws, false); err != nil {
		return nil, err
	}
	active := map[int]bool{}
	for _, s := range p.suppliers {
		active[int(s.ID)] = true
	}
	lines, unjudged := advice.BuyPlan(f, active)
	p.unjudged = unjudged
	if len(lines) > planLines {
		p.more = len(lines) - planLines
		lines = lines[:planLines]
	}
	for _, l := range lines {
		p.rows = append(p.rows, buyPlanRow{BuyLine: l, typed: strconv.FormatInt(l.Units, 10), units: l.Units, supplier: int64(l.Suggested), picked: true})
	}
	return p, nil
}

// read puts what the form says into the plan. changed is set when a ticked
// product is no longer in the plan, or more of it is on order than when the
// page was shown: ordering it again would buy it twice.
func (p *buyPlan) read(r *http.Request) (changed bool, problem string) {
	picked := map[int]bool{}
	for _, s := range r.PostForm["pick"] {
		if id, err := strconv.Atoi(s); err == nil {
			picked[id] = true
		}
	}
	known := func(id int64) bool {
		return slices.ContainsFunc(p.suppliers, func(s repository.Supplier) bool { return s.ID == id })
	}
	p.other, _ = strconv.ParseInt(r.PostFormValue("supplier"), 10, 64)
	if !known(p.other) {
		p.other = 0
	}
	found := 0
	for i := range p.rows {
		row := &p.rows[i]
		id := strconv.Itoa(row.ProductID)
		row.picked = picked[row.ProductID]
		if !r.PostForm.Has("units-" + id) {
			row.picked = false // it wasn't on the page
			continue
		}
		if row.picked {
			found++
			if r.PostFormValue("seen-"+id) != strconv.FormatInt(row.OnOrder+row.Unsent, 10) {
				changed = true
			}
		}
		row.typed = strings.TrimSpace(r.PostFormValue("units-" + id))
		n, err := strconv.ParseInt(strings.ReplaceAll(row.typed, ",", ""), 10, 64)
		row.units = n
		row.supplier, _ = strconv.ParseInt(r.PostFormValue("supplier-"+id), 10, 64)
		if row.supplier != 0 && !known(row.supplier) {
			row.supplier = 0
		}
		if !row.picked {
			if err != nil || n <= 0 || n > planMaxUnits {
				row.units = 0
			}
			continue
		}
		if err != nil || n <= 0 || n > planMaxUnits {
			row.units, row.problem = 0, "Enter a whole number of units from 1 to 1,000,000."
			problem = "Correct the marked quantities. Nothing was saved."
		} else if row.supplier == 0 && p.other == 0 {
			row.problem = "Choose a supplier."
			if problem == "" {
				problem = "Choose a supplier for the marked products. Nothing was saved."
			}
		}
	}
	if found < len(picked) {
		changed = true
	}
	if !changed && problem == "" && found == 0 {
		problem = "Tick at least one product to order."
	}
	return changed, problem
}

// from is the supplier a row is ordered from, 0 for none yet.
func (p *buyPlan) from(row buyPlanRow) int64 {
	if row.supplier != 0 {
		return row.supplier
	}
	return p.other
}

// line is a row as an order line: whole cases at the supplier's last price,
// or single units at the cost on file from one it was never bought from.
func (p *buyPlan) line(row buyPlanRow) repository.POLineInput {
	if o, ok := row.Offer(int(p.from(row))); ok {
		return repository.POLineInput{ProductID: row.ProductID, Units: int(o.Packs(row.units)), PackUnits: o.PackUnits, UnitCostCents: o.PackCents}
	}
	return repository.POLineInput{ProductID: row.ProductID, Units: int(row.units), PackUnits: 1, UnitCostCents: row.CostCents}
}

// orders are the ticked rows as draft orders, one for each supplier. Their
// keys come from the form's, so a form sent twice makes them once.
func (p *buyPlan) orders(token string) []repository.PurchaseOrderInput {
	var out []repository.PurchaseOrderInput
	at := map[int64]int{}
	for _, row := range p.rows {
		if !row.picked {
			continue
		}
		id := p.from(row)
		i, ok := at[id]
		if !ok {
			i = len(out)
			at[id] = i
			out = append(out, repository.PurchaseOrderInput{SupplierID: id, Note: "From the buying plan", Key: fmt.Sprintf("%s-%d", token, id)})
		}
		out[i].Lines = append(out[i].Lines, p.line(row))
	}
	return out
}

// lineText says what an order line comes to.
func lineText(l repository.POLineInput, cur currency.Currency) string {
	what := productUnits(int64(l.Units))
	if l.PackUnits > 1 {
		what = fmt.Sprintf("%d cases of %d (%s)", l.Units, l.PackUnits, productUnits(int64(l.Units)*int64(l.PackUnits)))
		if l.Units == 1 {
			what = fmt.Sprintf("1 case of %d", l.PackUnits)
		}
	}
	if l.UnitCostCents <= 0 {
		return what + ", no cost on file"
	}
	return what + " for " + cur.Cents(int64(l.Units)*l.UnitCostCents)
}

func productUnits(n int64) string {
	if n == 1 {
		return "1 unit"
	}
	return strconv.FormatInt(n, 10) + " units"
}

// planWhy explains a suggested quantity.
func planWhy(l advice.BuyLine) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Sells about %s. ", l.PerWeek)
	switch {
	case l.Stock <= 0:
		b.WriteString("Sold out")
	case l.DaysLeft < 1:
		fmt.Fprintf(&b, "%d left, less than a day's sales", l.Stock)
	case l.DaysLeft == 1:
		fmt.Fprintf(&b, "%d left, about 1 day", l.Stock)
	default:
		fmt.Fprintf(&b, "%d left, about %d days", l.Stock, l.DaysLeft)
	}
	if l.OnOrder > 0 {
		fmt.Fprintf(&b, ", %d on the way", l.OnOrder)
	}
	if l.Unsent > 0 {
		fmt.Fprintf(&b, ", %d in orders not sent yet", l.Unsent)
	}
	b.WriteString(". ")
	if l.LeadKnown {
		fmt.Fprintf(&b, "Delivery takes %d days.", l.LeadDays)
	} else {
		fmt.Fprintf(&b, "No delivery time on file, so %d days is assumed.", l.LeadDays)
	}
	return strings.Replace(b.String(), "takes 1 days", "takes 1 day", 1)
}

func (h *PurchasePlanHandler) show(w http.ResponseWriter, r *http.Request, status int, token string, p *buyPlan, problem string) {
	cur := businessCurrency(r)
	v := render.PurchasePlanView{Error: problem, Token: token, More: p.more, Other: p.other, Unjudged: p.unjudged,
		NotCounted: p.facts.NotCounted, Period: dateRange(p.facts.From, p.facts.To)}
	name := map[int64]string{}
	for _, s := range p.suppliers {
		name[s.ID] = s.Name
		v.Suppliers = append(v.Suppliers, render.SupplierRow{ID: s.ID, Name: s.Name})
	}
	type sum struct{ products, cents int64 }
	sums := map[int64]*sum{}
	var order []int64
	var all int64
	for _, row := range p.rows {
		line := render.PurchasePlanLine{ProductID: row.ProductID, Name: row.Name, Why: planWhy(row.BuyLine), Units: row.typed,
			SupplierID: row.supplier, Seen: row.OnOrder + row.Unsent, Picked: row.picked, Problem: row.problem}
		if row.supplier == 0 {
			v.NeedsOther = true
		}
		for i, o := range row.Offers {
			text := fmt.Sprintf("%s: %s a unit", o.Supplier, p.facts.UnitMoney(o.UnitCents))
			if o.PackUnits > 1 {
				text += fmt.Sprintf(", by the case of %d", o.PackUnits)
			}
			text += ", " + o.On.Format("Jan 2")
			if i == 0 && len(row.Offers) > 1 && row.Offers[1].UnitCents > o.UnitCents {
				text += " (lowest)"
			}
			line.Offers = append(line.Offers, text)
		}
		if row.units > 0 {
			l := p.line(row)
			line.Order = lineText(l, cur)
			if from := p.from(row); row.picked && from != 0 {
				s := sums[from]
				if s == nil {
					s = &sum{}
					sums[from], order = s, append(order, from)
				}
				s.products++
				s.cents += int64(l.Units) * l.UnitCostCents
				all += int64(l.Units) * l.UnitCostCents
				if l.UnitCostCents <= 0 {
					v.NoCost++
				}
			}
		}
		v.Lines = append(v.Lines, line)
	}
	for _, id := range order {
		v.Totals = append(v.Totals, render.PurchasePlanTotal{Supplier: name[id], Products: productCount(int(sums[id].products)), Cost: cur.Cents(sums[id].cents)})
	}
	if len(order) > 1 {
		v.Total = cur.Cents(all)
	}
	h.Renderer.RenderStatus(w, status, "purchase_plan", &render.RenderData{
		Account: accountFor(r), Title: "What to order", Description: "What to order now, how many and from whom",
		Page: "products", PurchasePlan: v,
	})
}
