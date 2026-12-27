package handlers

import (
	"aumkeeper/internal/currency"
	"context"
	"fmt"
	"log"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// DashboardHandler serves GET /dashboard: the workspace overview.
type DashboardHandler struct {
	Renderer     *render.Renderer
	Service      *services.DashboardService // nil when no database is configured
	Decisions    *repository.OwnerDecisionRepository
	PickupAlerts bool
	// Assistant shows the command bar; set when the assistant route is on.
	Assistant bool
	// ReviewNeeded reports whether the owner should review a claimed
	// business before its store is on (#870). Nil: never.
	ReviewNeeded func(ctx context.Context, workspaceID int) bool
	// Storefront loads the online store launch checklist; nil without a
	// database.
	Storefront repository.CommerceDB
	// Tours loads the owner's place in the first-sale tour (#1177). Nil
	// without a database: the tour is not shown.
	Tours *repository.FirstSaleTourRepository
}

func NewDashboardHandler(r *render.Renderer) *DashboardHandler {
	return &DashboardHandler{Renderer: r}
}

// WithService sets the service that loads the dashboard's numbers.
func (h *DashboardHandler) WithService(svc *services.DashboardService) *DashboardHandler {
	h.Service = svc
	return h
}

// DismissFirstRunPath hides the first-run guide (POST, owners and admins).
const DismissFirstRunPath = "/dashboard/first-run/dismiss"

func (h *DashboardHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case DismissFirstRunPath:
		h.dismissFirstRun(w, r)
		return
	case DashboardLifecyclePath:
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", "POST")
			http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
			return
		}
		h.saveLifecycle(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET")
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}

	data := &render.RenderData{
		Title:       "Dashboard",
		Description: "Your business at a glance",
		Page:        "dashboard",
	}
	acct, signedIn := AccountFrom(r.Context())
	if signedIn {
		data.Account = accountBar(acct)
		data.Welcome = r.URL.Query().Get("welcome") == "1"
		data.Joined = r.URL.Query().Get("joined") == "1"
		if h.ReviewNeeded != nil && acct.Role == domain.RoleOwner && acct.Workspace != nil {
			data.ReviewBusiness = h.ReviewNeeded(r.Context(), acct.Workspace.ID)
		}
		data.Account.SaveBlocked = data.Account.PlanEnded && r.URL.Query().Get("plan") == "ended"
		data.Dashboard.CanManage = acct.CanManageTeam()
		data.Dashboard.BusinessSetUp = acct.Workspace != nil && acct.Workspace.TimeZone != ""
		if h.PickupAlerts && data.Dashboard.CanManage {
			data.Dashboard.PickupAlertWorkspace = workspaceID(r)
		}
	}

	if h.Service == nil || !signedIn {
		data.Dashboard.Unavailable = true
	} else if o, err := h.Service.Overview(r.Context(), workspaceID(r), data.Dashboard.CanManage); err != nil {
		log.Println("❌ Dashboard error:", err)
		data.Dashboard.Unavailable = true
	} else {
		data.Dashboard.Currency = businessCurrency(r).Code
		fillDashboard(&data.Dashboard, o)
		if data.Dashboard.CanManage && h.Storefront != nil {
			data.Dashboard.Store = dashboardStore(r, h.Storefront)
		}
		if data.Dashboard.CanManage && h.Tours != nil && acct.Workspace != nil {
			if t, err := h.Tours.Get(r.Context(), acct.Workspace.ID, acct.User.ID); err != nil {
				log.Println("❌ Dashboard tour:", err)
			} else {
				data.Dashboard.Tour = firstSaleTourView(t)
				firstSaleCard(&data.Dashboard, t)
				if data.Dashboard.Tour != nil && !t.Started {
					// Keep the owner's place from the first time it is shown.
					if err := h.Tours.Begin(r.Context(), acct.Workspace.ID, acct.User.ID); err != nil {
						log.Println("❌ Dashboard tour:", err)
					}
				}
			}
		}
		if acct.Role == domain.RoleOwner && acct.Workspace != nil {
			lifecycle := dashboardLifecycle(o.Counts)
			data.Dashboard.Lifecycle = &lifecycle
			if h.Decisions != nil {
				h.loadDecisions(r, &data.Dashboard, acct)
			}
		}
		if acct.Workspace != nil && acct.Workspace.Industry == services.IndustryRestaurant {
			menuFirstSteps(&data.Dashboard)
		}
	}
	data.Dashboard.Assistant = h.Assistant && signedIn && !acct.IsStore()
	// A menu is a kitchen's quickest first products (#1103).
	data.Dashboard.MenuImport = data.Dashboard.Assistant && data.Dashboard.CanManage && acct.AllowsAum() &&
		strings.HasPrefix(data.Dashboard.FirstSaleHref, "/addproduct")
	h.Renderer.OK(w, "dashboard", data)
}

func (h *DashboardHandler) loadDecisions(r *http.Request, v *render.DashboardView, acct domain.Account) {
	ws := acct.Workspace.ID
	rows, err := h.Decisions.List(r.Context(), ws, acct.User.ID)
	if err != nil {
		v.DecisionFailed = true
		return
	}
	for _, d := range rows {
		item := render.DashboardDecision{ID: d.ID, Summary: d.Summary, Status: d.Status, Reason: d.Reason, ActorID: d.ActorID}
		switch d.Kind {
		case "workforce-shifts":
			item.Title, item.URL = "Long shifts", "/timesheet/review"
		case "receivables":
			item.Title, item.URL = "Overdue invoices", "/invoices"
		case "inventory":
			item.Title, item.URL = "Low stock", "/products"
		case "workforce-tasks":
			item.Title, item.URL = "Overdue tasks", "/tasks"
		case "gross-loss":
			item.Title, item.URL = "Gross loss", "/executive"
		case "cost-coverage":
			item.Title, item.URL = "Missing costs", "/executive#gross-profit"
		default:
			item.Title = "Business exception"
		}
		if d.DecidedAt != nil {
			item.Date = d.DecidedAt.In(config.BusinessLocation(r.Context(), config.Location())).Format("Jan 2, 2006 · 3:04 PM MST")
		}
		if d.Status == "pending" {
			v.PendingDecisions = append(v.PendingDecisions, item)
		} else {
			v.DecisionHistory = append(v.DecisionHistory, item)
		}
	}
}

func (h *DashboardHandler) dismissFirstRun(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	acct, signedIn := AccountFrom(r.Context())
	if !signedIn || !acct.CanManageTeam() {
		http.Error(w, "Only owners and admins can change the dashboard guide.", http.StatusForbidden)
		return
	}
	if h.Service == nil {
		http.Error(w, "The dashboard is unavailable right now. Please try again shortly.", http.StatusServiceUnavailable)
		return
	}
	if err := h.Service.DismissFirstRun(r.Context(), workspaceID(r)); err != nil {
		log.Println("❌ dismiss first run:", err)
		http.Error(w, "Could not hide the guide. Please try again.", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/dashboard", http.StatusSeeOther)
}

// firstSaleCard keeps the first-sale card off New sale while there is
// nothing to sell there: the only product is a draft or out of stock (#1328,
// #1329). It asks for the same thing as step 1 of the tour.
func firstSaleCard(v *render.DashboardView, t repository.FirstSaleTour) {
	if !v.FirstSaleShow {
		return
	}
	if todo, ok := firstStepTodo(t); ok {
		v.FirstSaleHref, v.FirstSaleLabel, v.FirstSaleHint = todo.Href, todo.Label, todo.Hint
	} else if !t.HasProduct && !t.HasSale && !t.HasOrder {
		addProductCard(v)
	}
}

// addProductCard sends the first-sale card to the add-product page.
func addProductCard(v *render.DashboardView) {
	v.FirstSaleHref, v.FirstSaleLabel = "/addproduct?next=order", "Add your first product"
	v.FirstSaleHint = "Add one thing you sell, with its price and how many you have. Then you go straight to your first sale."
}

// firstSaleLabel is the primary action for a business with no sale yet, on
// the dashboard and right after going online (#1328).
const firstSaleLabel = "Record your first sale"

// menuFirstSteps puts a restaurant's first-sale card and tour in menu
// words (#1296). Links and progress stay as they are; only the words change.
// Stock is counted unless the item is marked made to order (#1158), so the
// hint asks how many can be made today and names the other choice.
func menuFirstSteps(v *render.DashboardView) {
	const (
		addLabel = "Add your first menu item"
		addHint  = "Add one dish you serve, with its price and how many you can make today, or tick Made to order."
		sellHint = "Pick the dish and place the order, just like at the counter."

		stockLabel  = "Add stock for your menu item"
		stockHint   = "It shows as out of stock at the counter until you enter how many you can make today."
		reviewLabel = "Check your menu item and go online"
	)
	switch v.FirstSaleLabel {
	case "Add your first product":
		v.FirstSaleLabel = addLabel
		v.FirstSaleHint = addHint + " Then you go straight to your first order."
	case firstSaleLabel:
		v.FirstSaleLabel = "Ring up your first order"
		v.FirstSaleHint = "Ring up an order. Your receipt appears once it's placed."
	case stockFirstLabel:
		v.FirstSaleLabel, v.FirstSaleHint = stockLabel, stockHint
	case reviewDraftLabel:
		v.FirstSaleLabel = reviewLabel
	}
	if v.Tour == nil {
		return
	}
	for i := range v.Tour.Steps {
		// These two link to one product, so they are known by their words.
		switch v.Tour.Steps[i].Label {
		case stockFirstLabel:
			v.Tour.Steps[i].Label, v.Tour.Steps[i].Hint = stockLabel, stockHint
		case reviewDraftLabel:
			v.Tour.Steps[i].Label = reviewLabel
		}
		switch v.Tour.Steps[i].Href {
		case "/addproduct?next=order":
			v.Tour.Steps[i].Label, v.Tour.Steps[i].Hint = addLabel, addHint
		case "/addorder":
			v.Tour.Steps[i].Label, v.Tour.Steps[i].Hint = "Ring up an order", sellHint
		case "":
			if v.Tour.Steps[i].Label == "See your sale in your sales list" {
				v.Tour.Steps[i].Label = "See your order in your sales list"
			}
		}
	}
	v.Tour.Menu = true
}

// firstRunSteps is the shortest path to a new owner's first staff
// scorecard: add someone, give them a task, rate it once it's done.
func firstRunSteps(c repository.DashboardCounts) []render.SetupStep {
	rate := render.SetupStep{Label: "Rate the finished task", Href: "/tasks", Done: c.Reviews > 0,
		Hint: "Mark the task done (or wait for them to), then rate it."}
	if c.TaskToRate > 0 {
		// After rating, land on their scorecard: the moment it pays off.
		rate.Href = fmt.Sprintf("/performance/tasks/%d/review?next=%%2Fperformance%%2Fstaff%%2F%d", c.TaskToRate, c.TaskToRateStaff)
		rate.Hint = "It's done. Rate how it went to start their scorecard."
	}
	return []render.SetupStep{
		{Label: "Add a staff member", Href: "/addstaff", Done: c.Staff > 0,
			Hint: "Just a name, role and email to start."},
		{Label: "Assign them a task", Href: "/addtask?next=%2Fdashboard", Done: c.AssignedTasks > 0,
			Hint: "Something small for today, like opening the store."},
		rate,
	}
}

// fillDashboard turns the overview into display strings.
func fillDashboard(v *render.DashboardView, o services.Overview) {
	money := currency.For(v.Currency)
	c := o.Counts
	v.Greeting = greeting(o.Now)
	v.Date = o.Now.Format("Monday, January 2")
	v.OpenTasks, v.OverdueTasks = c.OpenTasks, c.OverdueTasks
	v.ActiveStaff, v.Members, v.PendingInvites = c.ActiveStaff, c.Members, c.PendingInvites

	if o.Money && !o.MoneyFailed {
		fillMoney(v, o)
	}
	v.MoneyFailed = o.MoneyFailed

	v.ClockFailed = o.ClockFailed
	v.OnClockCount = len(o.OnClock)
	for _, st := range o.OnClock {
		d := st.OpenShift.Duration(o.Now)
		v.OnClock = append(v.OnClock, render.DashboardOnClock{
			Name:     st.Name,
			Initials: initials(st.Name),
			Role:     st.Role,
			Since:    st.OpenShift.ClockIn.In(o.Location).Format("3:04 PM"),
			For:      formatDuration(d),
			Long:     d >= services.LongShift,
		})
	}

	// Needs attention: most urgent first.
	b := o.Business
	if o.Money && !o.MoneyFailed {
		if b.OverdueCount > 0 {
			v.Attention = append(v.Attention, render.AttentionItem{
				Icon: "receipt", Tone: "red", Href: "/invoices",
				Title:  plural(b.OverdueCount, "invoice") + " overdue",
				Detail: money.Format(b.Overdue) + " past due. Review balances and follow up.",
			})
		}
	}
	if c.OverdueTasks > 0 {
		v.Attention = append(v.Attention, render.AttentionItem{
			Icon: "tasks", Tone: "red", Href: "/tasks",
			Title:  plural(c.OverdueTasks, "task") + " overdue",
			Detail: plural(c.OpenTasks, "open task") + " in all. Review assignments and due dates.",
		})
	}
	if o.Money && !o.MoneyFailed {
		if b.OpenOrders > 0 {
			v.Attention = append(v.Attention, render.AttentionItem{
				Icon: "bag", Tone: "blue", Href: "/orders",
				Title:  plural(b.OpenOrders, "order") + " to fulfill",
				Detail: "Review waiting orders and confirm fulfillment.",
			})
		}
		if b.Restock > 0 {
			v.Attention = append(v.Attention, render.AttentionItem{
				Icon: "box", Tone: "orange", Href: "/products?show=restock",
				Title:  plural(b.Restock, "product") + " to restock",
				Detail: "Review stock and approve replenishment if needed.",
			})
		}
		if b.Uncounted > 0 {
			v.Attention = append(v.Attention, render.AttentionItem{
				Icon: "box", Tone: "blue", Href: "/products?show=uncounted",
				Title:  plural(b.Uncounted, "product") + " not counted yet",
				Detail: "Count what is on the shelf so AumKeeper knows what you have.",
			})
		}
	}
	if o.Money && !o.MoneyFailed && o.Profit != nil && (o.Profit.MissingOrders > 0 || o.Profit.MissingReversals > 0) {
		v.Attention = append(v.Attention, render.AttentionItem{
			Icon: "receipt", Tone: "orange", Href: "/executive#gross-profit",
			Title:  "Gross profit needs cost data",
			Detail: fmt.Sprintf("Sales missing historical costs: %d. Returns missing historical costs: %d.", o.Profit.MissingOrders, o.Profit.MissingReversals),
		})
	}
	if o.LongShifts > 0 {
		// Clocking someone out saves the time of the tap, so a forgotten
		// clock-out is fixed where the real end time is entered (#1693).
		// Members can't change hours; the time clock shows them who it is.
		item := render.AttentionItem{
			Icon: "clock", Tone: "orange", Href: "/timesheet/review",
			Title:  plural(o.LongShifts, "shift") + " open over 12 hours",
			Detail: "May have forgotten to clock out. Enter the time they left.",
		}
		if !v.CanManage {
			item.Href = "/timeclock"
			item.Detail = "May have forgotten to clock out. Ask an owner or admin to enter the time they left."
		}
		v.Attention = append(v.Attention, item)
	}

	if v.CanManage {
		// The path to a paying business (#940): each step ticks from the
		// business's own records, and the card hides once all are done.
		v.Setup = []render.SetupStep{
			{Label: "Set your business time zone", Href: "/data", Done: v.BusinessSetUp,
				Hint: "So sales, reports and pickup times use your local day."},
			{Label: "Add a product", Href: "/addproduct?next=order", Done: c.Products > 0},
			{Label: "Make your first sale", Href: "/addorder", Done: c.Orders > 0},
			{Label: "Publish your online store", Href: "/online-store", Done: c.HasPublishedStore},
		}
	} else {
		v.Setup = []render.SetupStep{
			{Label: "Clock in a shift", Href: "/timeclock", Done: c.HasShifts},
		}
	}
	for _, s := range v.Setup {
		if s.Done {
			v.SetupDone++
		}
	}
	v.SetupPercent = 100 * v.SetupDone / len(v.Setup)

	if v.CanManage && c.Orders == 0 {
		v.FirstSaleShow = true
		if c.Products == 0 {
			addProductCard(v)
		} else {
			v.FirstSaleHref, v.FirstSaleLabel = "/addorder", firstSaleLabel
			v.FirstSaleHint = "Ring up a sale. Your receipt appears once it's placed."
		}
	}

	if v.CanManage {
		v.FirstRun = firstRunSteps(c)
		for _, s := range v.FirstRun {
			if s.Done {
				v.FirstRunDone++
			}
		}
		v.FirstRunPercent = 100 * v.FirstRunDone / len(v.FirstRun)
		v.ShowFirstRun = !c.FirstRunDismissed && v.FirstRunDone < len(v.FirstRun)
	}
}

func fillMoney(v *render.DashboardView, o services.Overview) {
	money := currency.For(v.Currency)
	b := o.Business
	v.SalesToday, v.OrdersToday = money.Format(b.SalesToday), b.OrdersToday
	v.SalesMonth, v.OrdersMonth = money.Format(b.SalesMonth), b.OrdersMonth
	v.Owed = money.Format(b.Owed)
	v.CollectedToday = money.Format(b.CollectedToday)
	v.CollectedMonth = money.Format(b.CollectedMonth)
	v.GrossProfit, v.ProfitNote = "Unavailable", "Profit data could not be loaded."
	if o.Profit != nil {
		if cents, ok := o.Profit.GrossProfit(); ok {
			v.GrossProfit = money.Format(float64(cents) / 100)
			v.ProfitNote = fmt.Sprintf("%d of %d fulfilled orders have captured costs; before operating expenses.", o.Profit.TotalOrders, o.Profit.TotalOrders)
			if e := o.Profit.EstimatedCostCents; e != 0 {
				// Founder decision, 25 Dec 2026: a dish costed by the owner's
				// estimate, not a recipe, has an incomplete margin.
				v.ProfitNote += fmt.Sprintf(" Incomplete for dishes: %s of the cost is your own estimate, not what they cost to make.", money.Format(float64(e)/100))
			}
			if u := o.Profit.UncountedCostCents; u != 0 {
				v.ProfitNote += fmt.Sprintf(" Includes %s for ingredients your sales used beyond your stock count.", money.Format(float64(u)/100))
			}
		} else if o.Profit.MissingReversals > 0 {
			v.ProfitNote = fmt.Sprintf("Historical costs are missing from %d sales and %d reversals. Profit cannot be calculated.", o.Profit.MissingOrders, o.Profit.MissingReversals)
		} else {
			v.ProfitNote = fmt.Sprintf("%d of %d fulfilled orders have captured costs. %d missing; profit cannot be calculated.", o.Profit.TotalOrders-o.Profit.MissingOrders, o.Profit.TotalOrders, o.Profit.MissingOrders)
		}
	}
	if b.Overdue > 0 {
		v.Overdue = money.Format(b.Overdue)
	}

	weekday := o.Now.Format("Monday")
	v.TodayTrend = trend(b.SalesToday, b.SalesWeekAgo, "last "+weekday)
	if v.TodayTrend.Text == "" && b.SalesToday == 0 {
		v.TodayTrend.Text = "Net sales are zero today"
	} else if v.TodayTrend.Text == "" {
		v.TodayTrend.Text = "Net sales last " + weekday + " were " + money.Format(b.SalesWeekAgo)
	}
	prevMonth := o.Now.AddDate(0, 0, 1-o.Now.Day()).AddDate(0, -1, 0).Format("January")
	v.MonthTrend = trend(b.SalesMonth, b.SalesPrevMonth, "this point in "+prevMonth)

	var best, total float64
	for _, d := range b.Last7 {
		best = max(best, math.Abs(d.Amount))
		v.WeekHasNegative = v.WeekHasNegative || d.Amount < 0
		total += d.Amount
	}
	v.WeekTotal = money.Format(total)
	today := o.Now.Format("2006-01-02")
	amounts, todayIdx := make([]float64, 0, len(b.Last7)), -1
	for i, d := range b.Last7 {
		amounts = append(amounts, d.Amount)
		if d.Day.Format("2006-01-02") == today {
			todayIdx = i
		}
	}
	v.BestDay = bestDay(amounts, todayIdx)
	for _, d := range b.Last7 {
		bar := render.DashboardBar{
			Label:    d.Day.Format("Mon"),
			Amount:   money.Format(d.Amount),
			Today:    d.Day.Format("2006-01-02") == today,
			Negative: d.Amount < 0,
		}
		if best > 0 && d.Amount != 0 {
			// At least a sliver, so a small day is still visible.
			bar.Percent = max(6, int(math.Round(100*math.Abs(d.Amount)/best)))
		}
		v.Week = append(v.Week, bar)
	}

	for _, r := range o.RecentOrders {
		v.RecentOrders = append(v.RecentOrders, render.DashboardOrder{
			ID:          r.ID,
			Number:      domain.Order{Number: r.Number}.Code(),
			Customer:    r.Customer,
			Date:        relativeDay(r.Date, o.Now),
			Total:       money.Format(r.Total),
			Status:      r.Status,
			StatusLabel: orderStatusLabel(r.Status),
		})
	}
}

// trend compares now with before: "▲ 12% vs last Tuesday". It is empty
// when there is nothing to compare with.
func trend(now, before float64, label string) render.Trend {
	if before <= 0 {
		return render.Trend{}
	}
	pct := math.Round((now - before) / before * 100)
	switch {
	case pct > 0:
		return render.Trend{Text: fmt.Sprintf("▲ %.0f%% vs %s", pct, label), Up: true}
	case pct < 0:
		return render.Trend{Text: fmt.Sprintf("▼ %.0f%% vs %s", -pct, label), Down: true}
	default:
		return render.Trend{Text: "Same as " + label}
	}
}

func greeting(t time.Time) string {
	switch h := t.Hour(); {
	case h < 5:
		return "Good evening"
	case h < 12:
		return "Good morning"
	case h < 17:
		return "Good afternoon"
	default:
		return "Good evening"
	}
}

// relativeDay shows a date as "Today", "Yesterday" or "Dec 3". d is a
// calendar date (midnight UTC); now is in the workspace's time zone.
func relativeDay(d, now time.Time) string {
	y, m, dd := now.Date()
	today := time.Date(y, m, dd, 0, 0, 0, 0, time.UTC)
	date := time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, time.UTC)
	switch today.Sub(date) {
	case 0:
		return "Today"
	case 24 * time.Hour:
		return "Yesterday"
	}
	if d.Year() != y {
		return d.Format("Jan 2, 2006")
	}
	return d.Format("Jan 2")
}

func orderStatusLabel(s string) string {
	switch s {
	case domain.OrderStatusOpen:
		return "Open"
	case domain.OrderStatusFulfilled:
		return "Fulfilled"
	case domain.OrderStatusCancelled:
		return "Cancelled"
	}
	return s
}

// plural writes "1 order", "3 orders".
func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return strconv.Itoa(n) + " " + noun + "s"
}

// initials takes the first letter of the first two words: "Jane Doe" → "JD".
func initials(name string) string {
	var out []rune
	for _, w := range strings.Fields(name) {
		for _, r := range w {
			out = append(out, unicode.ToUpper(r))
			break
		}
		if len(out) == 2 {
			break
		}
	}
	if len(out) == 0 {
		return "?"
	}
	return string(out)
}

func accountBar(acct domain.Account) render.AccountBar {
	bar := render.AccountBar{Email: acct.User.Email, CanManageCash: acct.CanManageTeam(), CanFinance: acct.CanSeeFinance(), Accountant: acct.IsAccountant(), Store: acct.IsStore(),
		PlatformAdmin: acct.PlatformAdmin && !acct.IsStore()}
	if f := strings.Fields(acct.User.FullName); len(f) > 0 {
		bar.FirstName = f[0]
	}
	if acct.Workspace != nil {
		bar.WorkspaceName = acct.Workspace.Name
		bar.Currency, bar.Tax = acct.Workspace.Currency, acct.Workspace.Tax()
		bar.PurchaseTax, bar.CostTaxHint = acct.Workspace.PurchaseTax, costTaxHint(*acct.Workspace)
		if t := acct.Workspace.SaleTax; t.Inclusive {
			bar.PriceTaxRate = t.Rate
		}
		bar.Business = strconv.Itoa(acct.Workspace.ID)
		bar.Scope = "w" + bar.Business + "u" + strconv.Itoa(acct.User.ID)
		if acct.IsStore() {
			// A staff PIN session has no user id (User.ID is 0), so "u0"
			// would be shared by every staff member on the store device.
			// Key their browser storage by their own staff id instead.
			bar.Scope = "w" + bar.Business + "s" + strconv.Itoa(acct.StoreStaffID)
		}
		bar.NoAum = !acct.AllowsAum()
		sub := acct.Workspace.Subscription
		switch sub.Access(now()) {
		case domain.AccessReadOnly:
			bar.PlanEnded = true
		case domain.AccessGrace:
			bar.PaymentDue = true
		default:
			bar.TrialDaysLeft = sub.TrialDaysLeft(now())
		}
	}
	return bar
}

// dashboardStore summarizes the launch checklist for a business that has
// started an online store; nil when it has none or the checklist failed.
func dashboardStore(r *http.Request, db repository.CommerceDB) *render.DashboardStore {
	ready, err := repository.LoadStorefrontReadiness(r.Context(), db, workspaceID(r))
	if err != nil {
		log.Printf("dashboard store readiness unavailable workspace=%d: %v", workspaceID(r), err)
		return nil
	}
	if len(ready.Checks) == 0 || !ready.Checks[0].Done {
		return nil
	}
	v := &render.DashboardStore{Live: ready.Live, Ready: ready.Ready(), Warnings: len(ready.Warnings)}
	v.Done, v.Total = ready.Required()
	if next := ready.Next(); next != nil && next.Required {
		v.Next, v.NextHint = next.Label, next.Hint
	}
	return v
}
