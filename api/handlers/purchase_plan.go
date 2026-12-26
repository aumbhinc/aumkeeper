package handlers

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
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
	planLines    = 100 // products on the page, fewer than an order may have
	planMaxUnits = 1_000_000
)

func init() {
	purchasingNotices["planned"] = "Draft orders saved, one for each supplier. Nothing is on order until you approve them."
	purchasingNotices["plannedDup"] = "The orders of that plan were already made, so nothing changed. To change them, open them here."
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
	badUnits bool // the problem is in the quantity
	gone     bool // the supplier the form names can't be ordered from any more
}

// buyPlan is everything the page and the orders are made from.
type buyPlan struct {
	facts     *advice.Facts
	rows      []buyPlanRow
	all       int // products to order, also those not in rows
	covered   int // running low, but in orders not sent yet
	unjudged  int
	suppliers []repository.Supplier
	other     int64
	dropped   int // ticked products that don't need ordering any more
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
		if h.already(w, r) {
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
		p.rows = p.rows[:min(len(p.rows), planLines)]
		h.show(w, r, http.StatusOK, newFormToken(), p, "")
		return
	}
	token := poFormKey(r)
	if token == "" {
		token = newFormToken()
	}
	const conflict = "What is in stock or on order has changed since this page was opened, so nothing was saved. The changed products are marked and have new quantities. Check them and try again."
	changed, problem := p.read(r)
	switch {
	case changed:
		// The first of two quick presses may have saved since we looked.
		if !h.already(w, r) {
			h.show(w, r, http.StatusConflict, token, p, conflict)
		}
	case problem != "":
		h.show(w, r, http.StatusUnprocessableEntity, token, p, problem)
	case r.PostFormValue("action") != "draft":
		h.show(w, r, http.StatusOK, token, p, "")
	case p.unseen(r):
		h.show(w, r, http.StatusOK, token, p, "You chose another supplier, so the prices or quantities below are new. Nothing was saved yet. Check them, then make the orders.")
	default:
		orders, shown := p.orders()
		ids, again, err := repository.CreatePlannedOrders(r.Context(), h.Pool, acct.Workspace.ID, token, orders, shown, acct.User)
		switch {
		case errors.Is(err, repository.ErrPOChanged):
			// Somebody was quicker: show the plan as it is now.
			if p, err = h.load(r, acct.User.ID); err != nil {
				h.unavailable(w, "plan", err)
				return
			}
			p.read(r)
			h.show(w, r, http.StatusConflict, token, p, conflict)
		case errors.Is(err, repository.ErrNotManager):
			http.Error(w, "Only the workspace owner or an admin can plan purchases.", http.StatusForbidden)
		case errors.Is(err, repository.ErrPOProduct), errors.Is(err, repository.ErrSupplierArchived), errors.Is(err, repository.ErrNotFound):
			h.show(w, r, http.StatusConflict, token, p, "A product or supplier in this plan was just removed. Nothing was saved. Open the plan again.")
		case errors.Is(err, repository.ErrPOLines):
			h.show(w, r, http.StatusUnprocessableEntity, token, p, "These orders are too large to save. Lower the largest quantities and try again.")
		case errors.Is(err, repository.ErrPOKey):
			h.show(w, r, http.StatusUnprocessableEntity, newFormToken(), p, "The orders could not be saved. Please try again.")
		case err != nil:
			log.Println("❌ Purchasing plan orders:", err)
			h.show(w, r, http.StatusInternalServerError, token, p, "The orders could not be saved. Please try again.")
		default:
			planDone(w, r, ids, again)
		}
	}
}

// already answers a form that has made its orders before by going to them. It
// reports whether it answered.
func (h *PurchasePlanHandler) already(w http.ResponseWriter, r *http.Request) bool {
	ids, err := repository.PurchaseOrdersOfForm(r.Context(), h.Pool, workspaceID(r), poFormKey(r))
	if err != nil {
		h.unavailable(w, "find orders", err)
		return true
	}
	if len(ids) > 0 {
		planDone(w, r, ids, true)
	}
	return len(ids) > 0
}

// planDone goes to the one order made, or to the list.
func planDone(w http.ResponseWriter, r *http.Request, ids []int64, again bool) {
	one, many := "created", "planned"
	if again {
		one, many = "plannedDup", "plannedDup"
	}
	to := PurchasingPath + "?done=" + many
	if len(ids) == 1 {
		to = fmt.Sprintf("%s/orders/%d?done=%s", PurchasingPath, ids[0], one)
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
	leads := map[int]int{}
	for _, s := range p.suppliers {
		leads[int(s.ID)] = s.LeadTimeDays
	}
	lines, covered, unjudged := advice.BuyPlan(f, leads)
	p.covered, p.unjudged, p.all = covered, unjudged, len(lines)
	for _, l := range lines {
		p.rows = append(p.rows, buyPlanRow{BuyLine: l, typed: strconv.FormatInt(l.Units, 10), units: l.Units, supplier: int64(l.Suggested), picked: true})
	}
	return p, nil
}

// read puts what the form says into the plan and keeps the products that were
// on its page. changed is set when a ticked product no longer needs ordering,
// or there is more of it in stock and on order than the page showed: ordering
// it as typed would buy it twice, so its quantity goes back to what is needed
// now.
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
	const goneText = "That supplier can't be ordered from any more. Choose another."
	fail := func(row *buyPlanRow, mark, what string) {
		row.problem = mark
		if problem == "" {
			problem = what + " Nothing was saved."
		}
	}
	p.rows = slices.DeleteFunc(p.rows, func(row buyPlanRow) bool { return !r.PostForm.Has("units-" + strconv.Itoa(row.ProductID)) })
	p.rows = p.rows[:min(len(p.rows), planLines)]
	found := 0
	for i := range p.rows {
		row := &p.rows[i]
		id := strconv.Itoa(row.ProductID)
		row.picked = picked[row.ProductID]
		if row.picked {
			found++
		}
		from := strings.TrimSpace(r.PostFormValue("supplier-" + id))
		row.supplier, _ = strconv.ParseInt(from, 10, 64)
		if row.gone = from != "" && !known(row.supplier); row.gone {
			row.supplier = 0
		}
		if seen, err := strconv.ParseInt(r.PostFormValue("seen-"+id), 10, 64); err != nil || row.have() > seen {
			row.units = row.Need(int(p.from(*row)))
			row.typed = strconv.FormatInt(row.units, 10)
			row.problem = fmt.Sprintf("Changed since you opened this page: now %d in stock, %d on the way and %d in orders not sent yet.", row.Stock, row.OnOrder, row.Unsent)
			changed = changed || row.picked
			if row.units == 0 {
				row.picked = false
				row.problem += " None needed from this supplier."
			}
			if row.gone {
				row.problem += " " + goneText
			}
			continue
		}
		row.typed = strings.TrimSpace(r.PostFormValue("units-" + id))
		row.units = wholeUnits(row.typed)
		switch {
		case !row.picked:
		case row.units == 0:
			row.badUnits = true
			fail(row, "Enter a whole number of units from 1 to 1,000,000.", "Correct the marked quantities.")
		case row.gone:
			fail(row, goneText, "Choose a supplier for the marked products.")
		case p.from(*row) == 0:
			fail(row, "Choose a supplier.", "Choose a supplier for the marked products.")
		}
	}
	p.dropped = len(picked) - found
	if !changed && p.dropped == 0 && problem == "" && found == 0 {
		problem = "Tick at least one product to order."
	}
	return changed || p.dropped > 0, problem
}

var unitsTyped = regexp.MustCompile(`^(\d+|\d{1,3}(,\d{3})+)$`)

// wholeUnits reads a quantity such as 1200 or 1,200, 0 when it isn't one.
func wholeUnits(s string) int64 {
	if !unitsTyped.MatchString(s) {
		return 0
	}
	n, err := strconv.ParseInt(strings.ReplaceAll(s, ",", ""), 10, 64)
	if err != nil || n > planMaxUnits {
		return 0
	}
	return n
}

// have is how many units there are, in stock and in orders.
func (row buyPlanRow) have() int64 { return max(row.Stock, 0) + row.OnOrder + row.Unsent }

// unseen reports whether a ticked product is now ordered from a supplier other
// than the one its price and quantity on the page were for, with another price
// or quantity: the owner should see those before there is an order.
func (p *buyPlan) unseen(r *http.Request) bool {
	return slices.ContainsFunc(p.rows, func(row buyPlanRow) bool {
		shown, _ := strconv.ParseInt(r.PostFormValue("shown-"+strconv.Itoa(row.ProductID)), 10, 64)
		if !row.picked || shown == p.from(row) {
			return false
		}
		before := row
		before.supplier, before.gone = shown, true
		return p.line(before) != p.line(row) || row.Need(int(shown)) != row.Need(int(p.from(row)))
	})
}

// from is the supplier a row is ordered from, 0 for none yet.
func (p *buyPlan) from(row buyPlanRow) int64 {
	if row.supplier != 0 || row.gone {
		return row.supplier
	}
	return p.other
}

// line is a row as an order line: whole cases at the supplier's last price,
// or single units at the cost on file from one with no price on record.
func (p *buyPlan) line(row buyPlanRow) repository.POLineInput {
	if o, ok := row.Offer(int(p.from(row))); ok {
		return repository.POLineInput{ProductID: row.ProductID, Units: int(o.Packs(row.units)), PackUnits: o.PackUnits, UnitCostCents: o.PackCents}
	}
	return repository.POLineInput{ProductID: row.ProductID, Units: int(row.units), PackUnits: 1, UnitCostCents: row.CostCents}
}

// orders are the ticked rows as draft orders, one for each supplier, and how
// many units of each product there are already.
func (p *buyPlan) orders() (out []repository.PurchaseOrderInput, shown map[int]int64) {
	at := map[int64]int{}
	shown = map[int]int64{}
	for _, row := range p.rows {
		if !row.picked {
			continue
		}
		id := p.from(row)
		i, ok := at[id]
		if !ok {
			i = len(out)
			at[id] = i
			out = append(out, repository.PurchaseOrderInput{SupplierID: id, Note: "From the buying plan"})
		}
		out[i].Lines = append(out[i].Lines, p.line(row))
		shown[row.ProductID] = row.have()
	}
	return out, shown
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

// planWhy explains the quantity needed from a supplier.
func planWhy(l advice.BuyLine, from int64) string {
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
	if days, known := l.Lead(int(from)); known {
		fmt.Fprintf(&b, "Delivery takes %d days.", days)
	} else {
		fmt.Fprintf(&b, "No delivery time on file, so %d days is assumed.", days)
	}
	return strings.Replace(b.String(), "takes 1 days", "takes 1 day", 1)
}

func (h *PurchasePlanHandler) show(w http.ResponseWriter, r *http.Request, status int, token string, p *buyPlan, problem string) {
	cur := businessCurrency(r)
	v := render.PurchasePlanView{Error: problem, Token: token, More: p.all - len(p.rows), Cut: p.facts.Cut, Dropped: p.dropped, Other: p.other, Covered: p.covered, Unjudged: p.unjudged,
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
		line := render.PurchasePlanLine{ProductID: row.ProductID, Name: row.Name, Why: planWhy(row.BuyLine, p.from(row)), Units: row.typed,
			SupplierID: row.supplier, Shown: p.from(row), Gone: row.gone, Seen: row.have(), Picked: row.picked, Problem: row.problem, BadUnits: row.badUnits}
		if row.supplier == 0 {
			v.NeedsOther = true
			if row.picked && p.from(row) == 0 {
				v.NoSupplier++
			}
		}
		// The page suggests a quantity for one supplier. Another may take
		// longer or be quicker to deliver.
		if need := row.Need(int(p.from(row))); need != row.Units && need != row.units && row.units > 0 {
			line.Note = fmt.Sprintf("With this delivery time, %s would be enough.", productUnits(need))
			if need > row.units {
				line.Note = fmt.Sprintf("With this delivery time you need %s.", productUnits(need))
			}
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
		if o := row.Unnamed; o != nil {
			line.Offers = append(line.Offers, fmt.Sprintf("Last delivery, no supplier recorded: %s a unit, %s", p.facts.UnitMoney(o.UnitCents), o.On.Format("Jan 2")))
		}
		if row.units > 0 {
			l := p.line(row)
			line.Order = lineText(l, cur)
			if _, ok := row.Offer(int(p.from(row))); !ok && l.UnitCostCents > 0 {
				line.Order += ", at your cost on file"
			}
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
