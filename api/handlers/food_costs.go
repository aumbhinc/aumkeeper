package handlers

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// FoodCostsPath is the Food cost & accounting page (#1540).
const FoodCostsPath = "/food-costs"

// FoodCostStore is repository.FoodCostRepository.
type FoodCostStore interface {
	Methods(ctx context.Context, ws int) ([]domain.FoodCostMethod, error)
	SetMethod(ctx context.Context, ws, by int, m domain.FoodCostMethod) error
	Costs(ctx context.Context, ws int, from, to time.Time) (domain.FoodCosts, error)
	Dishes(ctx context.Context, ws, limit int) ([]repository.Dish, error)
	SaveEstimates(ctx context.Context, ws int, by domain.User, changes map[int]repository.Estimate) error
}

// FoodCostsHandler serves
//
//	GET  /food-costs            the figures, the choice and the estimates
//	POST /food-costs/method     choose how food reaches the books (owner)
//	POST /food-costs/estimates  save dishes' estimated cost
//
// Owners and admins only, as for the Ledger.
type FoodCostsHandler struct {
	Renderer *render.Renderer
	Store    FoodCostStore
	Period   func(context.Context) (from, to time.Time) // this month so far
}

const maxDishes = 200

var foodNotices = map[string]string{
	"method":    "Saved. It applies to food dated today or later. Nothing already recorded has changed.",
	"estimates": "Estimates saved.",
}

func (h *FoodCostsHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	acct, ok := AccountFrom(r.Context())
	if !ok || acct.Workspace == nil || acct.IsStore() {
		http.Error(w, "Sign in to a business to see its food costs.", http.StatusForbidden)
		return
	}
	if !acct.CanManageTeam() {
		http.Error(w, "Only an owner or administrator can see food costs.", http.StatusForbidden)
		return
	}
	switch r.Pattern {
	case "GET " + FoodCostsPath:
		h.show(w, r, acct, http.StatusOK, "", nil)
	case "POST " + FoodCostsPath + "/method":
		h.saveMethod(w, r, acct)
	case "POST " + FoodCostsPath + "/estimates":
		h.saveEstimates(w, r, acct)
	default:
		http.NotFound(w, r)
	}
}

func (h *FoodCostsHandler) done(w http.ResponseWriter, r *http.Request, what string) {
	http.Redirect(w, r, FoodCostsPath+"?done="+what, http.StatusSeeOther)
}

func (h *FoodCostsHandler) saveMethod(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	if acct.Role != domain.RoleOwner {
		h.show(w, r, acct, http.StatusForbidden, "Only the owner can choose how food cost reaches the books.", nil)
		return
	}
	_, today := h.Period(r.Context())
	m := domain.FoodCostMethod{Method: r.PostFormValue("method"), Accountant: strings.TrimSpace(r.PostFormValue("accountant")), StartsOn: today}
	problem := ""
	switch m.Method {
	case domain.FoodOutside:
	case domain.FoodWhenBought:
		m.CostCode, m.PayCode = r.PostFormValue("cost"), r.PostFormValue("pay")
		switch {
		case domain.FoodAccountName(domain.FoodCostAccounts, m.CostCode) == "":
			problem = "Choose the cost account your accountant wants for food."
		case domain.FoodAccountName(domain.FoodPayAccounts, m.PayCode) == "":
			problem = "Choose what you usually pay for food from."
		case m.Accountant == "" || r.PostFormValue("approved") != "1":
			problem = "This changes your accounting profit, so it needs your accountant's approval. Enter their name and tick the box."
		}
	default:
		problem = "Choose how food cost reaches your books."
	}
	if utf8.RuneCountInString(m.Accountant) > 120 {
		problem = "Keep the accountant's name under 120 characters."
	}
	if problem != "" {
		h.show(w, r, acct, http.StatusUnprocessableEntity, problem, &m)
		return
	}
	if err := h.Store.SetMethod(r.Context(), acct.Workspace.ID, acct.User.ID, m); err != nil {
		log.Println("❌ Food cost method:", err)
		h.show(w, r, acct, http.StatusInternalServerError, "Your choice could not be saved. Please try again.", &m)
		return
	}
	h.done(w, r, "method")
}

func (h *FoodCostsHandler) saveEstimates(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form submission.", http.StatusBadRequest)
		return
	}
	changes := map[int]repository.Estimate{}
	for _, v := range r.PostForm["dish"] {
		id, err := strconv.Atoi(v)
		was, err2 := strconv.ParseInt(r.PostFormValue("was"+v), 10, 64)
		if err != nil || err2 != nil || len(changes) > maxDishes {
			http.Error(w, "The page was out of date, so nothing was saved. Go back and refresh it.", http.StatusBadRequest)
			return
		}
		now, ok := moneyCents(r.PostFormValue("cost" + v))
		if !ok {
			h.show(w, r, acct, http.StatusUnprocessableEntity, "Nothing was saved. Enter each estimate as an amount such as 2.75, or leave it empty.", nil)
			return
		}
		if now != was {
			changes[id] = repository.Estimate{Was: was, Now: now}
		}
	}
	err := h.Store.SaveEstimates(r.Context(), acct.Workspace.ID, acct.User, changes)
	switch {
	case errors.Is(err, repository.ErrEstimateChanged):
		h.show(w, r, acct, http.StatusConflict, "Someone else changed an estimate while you were here, so nothing was saved. Check the figures below and try again.", nil)
	case errors.Is(err, repository.ErrNotFound):
		h.show(w, r, acct, http.StatusConflict, "One of these is no longer a made-to-order dish, so nothing was saved. Check the list below and try again.", nil)
	case err != nil:
		log.Println("❌ Food cost estimates:", err)
		h.show(w, r, acct, http.StatusInternalServerError, "The estimates could not be saved. Please try again.", nil)
	default:
		h.done(w, r, "estimates")
	}
}

// moneyCents reads "2.75" or "$2.75" exactly; "" is 0.
func moneyCents(s string) (int64, bool) {
	s = strings.ReplaceAll(strings.TrimPrefix(strings.TrimSpace(s), "$"), ",", "")
	if s == "" {
		return 0, true
	}
	whole, part, _ := strings.Cut(s, ".")
	if whole == "" {
		whole = "0"
	}
	if len(whole) > 7 || len(part) > 2 || strings.Trim(whole+part, "0123456789") != "" {
		return 0, false
	}
	n, err := strconv.ParseInt(whole+(part + "00")[:2], 10, 64)
	return n, err == nil
}

func (h *FoodCostsHandler) show(w http.ResponseWriter, r *http.Request, acct domain.Account, status int, problem string, typed *domain.FoodCostMethod) {
	ctx, ws := r.Context(), acct.Workspace.ID
	from, to := h.Period(ctx)
	costs, err := h.Store.Costs(ctx, ws, from, to)
	var methods []domain.FoodCostMethod
	if err == nil {
		methods, err = h.Store.Methods(ctx, ws)
	}
	var dishes []repository.Dish
	if err == nil {
		dishes, err = h.Store.Dishes(ctx, ws, maxDishes+1)
	}
	if err != nil {
		log.Println("❌ Food costs:", err)
		http.Error(w, "Food costs can't be shown right now. Nothing was lost. Try again in a moment.", http.StatusServiceUnavailable)
		return
	}
	v := render.FoodCostsView{
		Notice: foodNotices[r.URL.Query().Get("done")], Error: problem, IsOwner: acct.Role == domain.RoleOwner,
		Period: from.Format("Jan 2") + " – " + to.Format("Jan 2, 2006"),
		Any:    costs.Any(), Sales: domain.Dollars(costs.Sales), Estimate: domain.Dollars(costs.Estimate),
		Bought: domain.Dollars(costs.Bought), Posted: domain.Dollars(costs.Posted),
		EstimatedProfit: domain.Dollars(costs.Sales - costs.Estimate), NoEstimate: costs.NoEstimate, BooksGap: costs.BooksGap(currency.For(acct.Workspace.Currency).Format),
	}
	sales, estimate, bought := costs.Sales, costs.Estimate, costs.Bought
	if v.PreviewExample = sales <= 0 || bought <= 0; v.PreviewExample {
		sales, estimate, bought = 100_00, 30_00, 45_00
	}
	v.PreviewSales, v.PreviewEst, v.PreviewIn = domain.Dollars(sales), domain.Dollars(estimate), domain.Dollars(bought)
	v.Preview = []render.FoodPreview{
		{Method: "When I buy it", Cost: domain.Dollars(bought), Left: domain.Dollars(sales - bought)},
		{Method: "My accountant records it outside AumKeeper", Left: domain.Dollars(sales), Unknown: true},
	}

	var now domain.FoodCostMethod
	if len(methods) > 0 {
		now = methods[0]
	}
	v.Current, v.PostsWhen = methodWords(now), domain.FoodSpanWords(domain.FoodSpans(methods))
	if typed != nil {
		now = *typed
	}
	v.Method, v.CostCode, v.PayCode, v.Accountant = now.Method, now.CostCode, now.PayCode, now.Accountant
	for _, a := range domain.FoodCostAccounts {
		v.CostAccounts = append(v.CostAccounts, render.FoodAccountOption(a))
	}
	for _, a := range domain.FoodPayAccounts {
		v.PayAccounts = append(v.PayAccounts, render.FoodAccountOption(a))
	}
	for _, m := range methods {
		v.History = append(v.History, render.FoodMethodRow{When: m.At.Format("Jan 2, 2006"), From: m.StartsOn.Format("Jan 2, 2006"), What: methodWords(m), By: m.SetBy})
	}
	if v.MoreDishes = len(dishes) > maxDishes; v.MoreDishes {
		dishes = dishes[:maxDishes]
	}
	for _, d := range dishes {
		row := render.DishRow{ID: d.ID, Name: strings.TrimSpace(d.Name + " " + d.Variant), Price: domain.Dollars(d.Price), Was: d.Cost, HasCost: d.Cost > 0,
			Left: domain.Dollars(d.Price - d.Cost), OverPrice: d.Cost > 0 && d.Price > 0 && d.Cost >= d.Price}
		if d.Cost > 0 {
			row.Cost = strconv.FormatFloat(domain.Dollars(d.Cost), 'f', 2, 64)
		}
		// Keep what was typed when the page comes back with a problem.
		if t, ok := r.PostForm["cost"+strconv.Itoa(d.ID)]; ok && problem != "" {
			row.Cost = t[0]
		}
		v.Dishes = append(v.Dishes, row)
	}
	data := &render.RenderData{Title: "Food cost & accounting • AumKeeper", Page: "foodcosts", FoodCosts: v, Account: accountFor(r)}
	h.Renderer.RenderStatus(w, status, "foodcosts", data)
}

func methodWords(m domain.FoodCostMethod) string {
	switch m.Method {
	case domain.FoodWhenBought:
		return "When I buy it: to " + domain.FoodAccountName(domain.FoodCostAccounts, m.CostCode) + " (" + m.CostCode + "), usually paid from " +
			domain.FoodAccountName(domain.FoodPayAccounts, m.PayCode) + ". Approved by " + m.Accountant + "."
	case domain.FoodOutside:
		return "My accountant records it outside AumKeeper."
	}
	return ""
}
