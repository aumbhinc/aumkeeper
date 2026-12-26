package handlers

import (
	"cmp"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"aumkeeper/internal/config"
	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	moneyc "aumkeeper/internal/money"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// PricingCheckHandler serves the three pricing checks for owners and
// admins (#386):
//
//	GET  /pricing-checks        recent checks and the start form
//	POST /pricing-checks        snapshot a scenario and start the checks
//	GET  /pricing-checks/{id}   the steps; ?try=12.50 previews a price without saving
//	POST /pricing-checks/{id}   action=verify|test|compare|decide|update_plan
type PricingCheckHandler struct {
	Renderer *render.Renderer
	DB       repository.PricingCheckDB
	Location *time.Location
}

func NewPricingCheckHandler(r *render.Renderer, db repository.PricingCheckDB, loc *time.Location) *PricingCheckHandler {
	return &PricingCheckHandler{Renderer: r, DB: db, Location: loc}
}

var pricingNotices = map[string]string{
	"verify":  "Costs marked as verified.",
	"test":    "Test price saved. Your plan price has not changed.",
	"compare": "Demand comparison recorded.",
	"decide":  "Decision recorded.",
	"plan":    "Plan price updated.",
}

var pricingDecisionLabels = map[string]string{
	domain.PricingKeep:   "Keep the plan price",
	domain.PricingChange: "Change to the tested price",
	domain.PricingRework: "Rework costs or price first",
}

func (h *PricingCheckHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	acct, ok := AccountFrom(r.Context())
	if !ok || !acct.CanManageTeam() {
		http.Error(w, "Only the workspace owner or an admin can run pricing checks.", http.StatusForbidden)
		return
	}
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Invalid form submission.", http.StatusBadRequest)
			return
		}
	}
	id, _ := strconv.Atoi(r.PathValue("id"))
	switch {
	case id == 0 && r.Method == http.MethodGet:
		h.start(w, r, http.StatusOK, "", render.PricingCheckView{
			Price: r.URL.Query().Get("price"), UnitCost: r.URL.Query().Get("cost"),
			Fixed: r.URL.Query().Get("fixed"), Units: r.URL.Query().Get("units"), Label: r.URL.Query().Get("label")})
	case id == 0 && r.Method == http.MethodPost:
		h.create(w, r, acct)
	case r.Method == http.MethodGet:
		h.detail(w, r, id, http.StatusOK, "")
	case r.Method == http.MethodPost:
		h.act(w, r, acct, id)
	default:
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	}
}

func (h *PricingCheckHandler) render(w http.ResponseWriter, r *http.Request, status int, title string, v render.PricingCheckView) {
	w.Header().Set("Cache-Control", "private, no-store")
	h.Renderer.RenderStatus(w, status, "pricing_check", &render.RenderData{
		Account: accountFor(r), Title: title, Description: "Check your costs, test a price and compare demand with break-even",
		Page: "products", PricingCheck: v,
	})
}

// parsePricingScenario reads the start form's dollar amounts and units.
func parsePricingScenario(price, cost, fixed, units string) (domain.PricingScenario, error) {
	var s domain.PricingScenario
	bad := func(msg string) error { return fmt.Errorf("%w: %s", domain.ErrInvalidPricingScenario, msg) }
	p, err := moneyc.Parse(price)
	if err != nil {
		return s, bad("enter the selling price as dollars, such as 12.50")
	}
	c, err := moneyc.Parse(cost)
	if err != nil {
		return s, bad("enter the cost of one unit as dollars, such as 7.25")
	}
	f, err := moneyc.Parse(fixed)
	if err != nil {
		return s, bad("enter monthly fixed costs as dollars, such as 1500")
	}
	u, err := strconv.ParseInt(strings.TrimSpace(units), 10, 64)
	if err != nil {
		return s, bad("enter expected units a month as a whole number")
	}
	s = domain.PricingScenario{PriceCents: int64(p), UnitCostCents: int64(c), FixedCents: int64(f), Units: u}
	return s, s.Validate()
}

// priceHint asks again for the price to try or test.
func priceHint(cur currency.Currency, verb string) string {
	unit := "dollars"
	if cur.Code != currency.DefaultCode {
		unit = "an amount in " + cur.Code
	}
	return fmt.Sprintf("Enter the price to %s as %s above %s0, such as 12.50.", verb, unit, cur.Symbol)
}

// pricingMessage is the text after "invalid pricing scenario: ", with the
// limits it quotes in the business's currency.
func pricingMessage(cur currency.Currency, err error) string {
	msg := strings.TrimPrefix(err.Error(), domain.ErrInvalidPricingScenario.Error()+": ")
	if msg == "" {
		return "Check the numbers and try again."
	}
	return strings.ReplaceAll(strings.ToUpper(msg[:1])+msg[1:]+".", "$", cur.Symbol)
}

func (h *PricingCheckHandler) start(w http.ResponseWriter, r *http.Request, status int, errMsg string, v render.PricingCheckView) {
	cur := businessCurrency(r)
	loc := config.BusinessLocation(r.Context(), h.Location)
	v.Error, v.Token = errMsg, newFormToken()
	recent, err := repository.RecentPricingChecks(r.Context(), h.DB, workspaceID(r), 20)
	if err != nil {
		log.Println("❌ Pricing checks list:", err)
		v.Error, status = "Pricing checks are unavailable right now. Please try again.", http.StatusInternalServerError
	}
	for _, c := range recent {
		label := c.Label
		if label == "" {
			label = "Pricing checks #" + strconv.Itoa(c.ID)
		}
		v.Recent = append(v.Recent, render.PricingCheckRow{ID: c.ID, Label: label, Price: cur.Cents(c.PlanPriceCents),
			When: c.CreatedAt.In(loc).Format("Mon, Jan 2, 3:04 PM"), Status: pricingStatus(c)})
	}
	h.render(w, r, status, "Pricing checks", v)
}

func pricingStatus(c repository.PricingCheck) string {
	switch {
	case c.DecidedAt != nil:
		return pricingDecisionLabels[c.Decision]
	case c.ComparedAt != nil:
		return "Step 4 of 4: decision"
	case c.TestPriceCents != nil:
		return "Step 3 of 4: compare demand"
	case c.CostsVerifiedAt != nil:
		return "Step 2 of 4: test a price"
	}
	return "Step 1 of 4: verify costs"
}

func (h *PricingCheckHandler) create(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	f := r.PostForm
	typed := render.PricingCheckView{Label: strings.TrimSpace(f.Get("label")), Price: f.Get("price"), UnitCost: f.Get("cost"),
		Fixed: f.Get("fixed"), Units: f.Get("units")}
	price, err1 := typedMoney(r, typed.Price)
	cost, err2 := typedMoney(r, typed.UnitCost)
	fixed, err3 := typedMoney(r, typed.Fixed)
	if err := cmp.Or(err1, err2, err3); err != nil {
		h.start(w, r, http.StatusBadRequest, err.Error(), typed)
		return
	}
	s, err := parsePricingScenario(price, cost, fixed, typed.Units)
	if err != nil {
		h.start(w, r, http.StatusBadRequest, pricingMessage(businessCurrency(r), err), typed)
		return
	}
	if len(typed.Label) > 120 {
		h.start(w, r, http.StatusBadRequest, "Keep the name under 120 characters.", typed)
		return
	}
	token := f.Get("token")
	if len(token) > 64 {
		token = ""
	}
	id, err := repository.StartPricingCheck(r.Context(), h.DB, workspaceID(r), s, typed.Label, token, acct.User)
	if err != nil {
		log.Println("❌ Pricing checks start:", err)
		h.start(w, r, http.StatusInternalServerError, "The checks could not be started. Please try again.", typed)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/pricing-checks/%d", id), http.StatusSeeOther)
}

func pricingTable(cur currency.Currency, s domain.PricingScenario) (render.PricingTable, error) {
	res, err := s.Evaluate(cur)
	if err != nil {
		return render.PricingTable{}, err
	}
	t := render.PricingTable{Price: cur.Cents(s.PriceCents), UnitCost: cur.Cents(s.UnitCostCents),
		Contribution: cur.Cents(res.ContributionCents), ContributionLoss: res.ContributionCents < 0, Explanation: res.Explanation}
	switch {
	case !res.Reachable:
		t.BreakEven, t.NoBreakEven = "Not reachable at this price and cost", true
	case res.BreakEvenUnits == 0:
		t.BreakEven = "0 units (no fixed costs to cover)"
	default:
		t.BreakEven = fmt.Sprintf("%s units (%s in sales a month)", strconv.FormatInt(res.BreakEvenUnits, 10), cur.Cents(res.BreakEvenRevenueCents))
	}
	for _, l := range res.Levels {
		row := render.PricingLevelRow{Percent: l.Percent, Units: strconv.FormatInt(l.Units, 10), Revenue: cur.Cents(l.RevenueCents),
			Profit: cur.Cents(l.ProfitCents), Loss: l.ProfitCents < 0, Covers: l.CoversBreakEven}
		switch {
		case !res.Reachable:
			row.Verdict = "Cannot break even"
		case l.CoversBreakEven:
			row.Verdict = "Covers break-even"
		default:
			row.Verdict = fmt.Sprintf("Short by %d units", l.ShortUnits)
		}
		t.Rows = append(t.Rows, row)
	}
	return t, nil
}

func (h *PricingCheckHandler) detail(w http.ResponseWriter, r *http.Request, id, status int, errMsg string) {
	cur := businessCurrency(r)
	loc := config.BusinessLocation(r.Context(), h.Location)
	c, err := repository.GetPricingCheck(r.Context(), h.DB, workspaceID(r), id)
	if errors.Is(err, repository.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		log.Println("❌ Pricing checks detail:", err)
		http.Error(w, "These checks are unavailable right now. Please try again.", http.StatusInternalServerError)
		return
	}
	snap, err := pricingTable(cur, c.Scenario)
	if err != nil {
		log.Println("❌ Pricing checks snapshot:", err)
		http.Error(w, "These checks are unavailable right now.", http.StatusInternalServerError)
		return
	}
	d := &render.PricingCheckDetail{ID: c.ID, Label: c.Label, StartedBy: c.CreatedEmail, StartedAt: c.CreatedAt.In(loc).Format("Mon, Jan 2, 3:04 PM"),
		Fixed: cur.Cents(c.Scenario.FixedCents), Units: strconv.FormatInt(c.Scenario.Units, 10), Snapshot: snap,
		PlanPrice: cur.Cents(c.PlanPriceCents), PlanChanged: c.PlanPriceCents != c.Scenario.PriceCents,
		Compared: c.ComparedAt != nil, DecisionNote: c.DecisionNote, CostsNote: c.CostsNote}
	if d.Label == "" {
		d.Label = "Pricing checks #" + strconv.Itoa(c.ID)
	}
	if c.CostsVerifiedAt != nil {
		d.CostsVerified = c.CostsVerifiedAt.In(loc).Format("Mon, Jan 2, 3:04 PM")
	}
	step := 1
	switch {
	case c.DecidedAt != nil:
		step = 5
		d.Decision, d.DecisionLabel = c.Decision, pricingDecisionLabels[c.Decision]
		d.DecidedAt = c.DecidedAt.In(loc).Format("Mon, Jan 2, 3:04 PM")
	case c.ComparedAt != nil:
		step = 4
	case c.TestPriceCents != nil:
		step = 3
	case c.CostsVerifiedAt != nil:
		step = 2
	}
	d.Step = step
	var testCents *int64
	if c.TestPriceCents != nil {
		testCents = c.TestPriceCents
		d.TestSaved = true
		d.TestPriceValue = plainDollars(*c.TestPriceCents)
		d.TestPrice = d.TestPriceValue
		d.CanUpdatePlan = c.Decision == domain.PricingChange && c.PlanPriceCents != *c.TestPriceCents
	}
	// ?try= previews a price without saving anything.
	if try := strings.TrimSpace(r.URL.Query().Get("try")); try != "" && c.DecidedAt == nil {
		d.TestPrice = try
		plain, typedErr := typedMoney(r, try)
		cents, perr := moneyc.Parse(plain)
		scn := c.Scenario
		scn.PriceCents = int64(cents)
		if typedErr != nil {
			errMsg, status = typedErr.Error(), http.StatusBadRequest
		} else if perr != nil || scn.Validate() != nil {
			errMsg, status = priceHint(cur, "try"), http.StatusBadRequest
		} else {
			testCents, d.Exploring = &scn.PriceCents, true
		}
	}
	if testCents != nil {
		scn := c.Scenario
		scn.PriceCents = *testCents
		if t, err := pricingTable(cur, scn); err == nil {
			d.Test = &t
		}
	}
	v := render.PricingCheckView{Check: d, Error: errMsg, Notice: pricingNotices[r.URL.Query().Get("done")]}
	h.render(w, r, status, d.Label+" · Pricing checks", v)
}

func plainDollars(cents int64) string { return fmt.Sprintf("%d.%02d", cents/100, cents%100) }

func (h *PricingCheckHandler) act(w http.ResponseWriter, r *http.Request, acct domain.Account, id int) {
	ctx, ws, f := r.Context(), workspaceID(r), r.PostForm
	back := fmt.Sprintf("/pricing-checks/%d", id)
	note := strings.TrimSpace(f.Get("note"))
	if utf8.RuneCountInString(note) > 300 {
		note = string([]rune(note)[:300]) // by character, so an accent is never cut in half
	}
	var err error
	var done string
	switch f.Get("action") {
	case "verify":
		done, err = "verify", repository.VerifyPricingCosts(ctx, h.DB, ws, id, note)
	case "test":
		typed, typedErr := typedMoney(r, f.Get("test_price"))
		if typedErr != nil {
			h.detail(w, r, id, http.StatusBadRequest, typedErr.Error())
			return
		}
		cents, perr := moneyc.Parse(typed)
		if perr != nil || cents <= 0 {
			h.detail(w, r, id, http.StatusBadRequest, priceHint(businessCurrency(r), "test"))
			return
		}
		done, err = "test", repository.SavePricingTest(ctx, h.DB, ws, id, int64(cents))
	case "compare":
		done, err = "compare", repository.ComparePricingDemand(ctx, h.DB, ws, id)
	case "decide":
		decision := f.Get("decision")
		if !domain.ValidPricingDecision(decision) {
			h.detail(w, r, id, http.StatusBadRequest, "Choose one of the decisions.")
			return
		}
		done, err = "decide", repository.DecidePricing(ctx, h.DB, ws, id, decision, note)
	case "update_plan":
		// Plan updates need an explicit confirmation.
		if f.Get("confirm") != "yes" {
			h.detail(w, r, id, http.StatusBadRequest, "Tick the box to confirm the plan price update.")
			return
		}
		done, err = "plan", repository.ConfirmPricingPlanUpdate(ctx, h.DB, ws, id, acct.User)
	default:
		h.detail(w, r, id, http.StatusBadRequest, "Choose a step to record.")
		return
	}
	switch {
	case errors.Is(err, repository.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, domain.ErrInvalidPricingScenario):
		h.detail(w, r, id, http.StatusBadRequest, pricingMessage(businessCurrency(r), err))
	case errors.Is(err, repository.ErrPricingDecided):
		h.detail(w, r, id, http.StatusConflict, "These checks already have a decision, so nothing changed.")
	case errors.Is(err, repository.ErrPricingStep):
		h.detail(w, r, id, http.StatusConflict, "Finish the earlier steps first. Nothing was saved.")
	case err != nil:
		log.Println("❌ Pricing checks step:", err)
		h.detail(w, r, id, http.StatusInternalServerError, "That step could not be saved. Please try again.")
	default:
		http.Redirect(w, r, back+"?done="+done, http.StatusSeeOther)
	}
}
