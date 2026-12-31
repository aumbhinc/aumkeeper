package handlers

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// ListImportHandler adds many tasks, customers or orders at once
// (/tasks/import, /customers/import, /orders/import), and shifts, expenses and
// suppliers the same way (/schedule/import, /ledger/import, /purchasing/import): paste a list or choose
// a CSV, check it, then add it (#1678). Owners and admins only.
type ListImportHandler struct {
	Renderer *render.Renderer
	Service  *services.ListImportService // nil when no database is configured
}

func NewListImportHandler(r *render.Renderer, s *services.ListImportService) *ListImportHandler {
	return &ListImportHandler{Renderer: r, Service: s}
}

// listPages are the words of each page.
var listPages = map[string]render.ListImportView{
	services.ListTasks: {
		Nav: "staffs", Title: "Add several tasks", Intro: "What to do is enough. The rest is optional.",
		Label:       "One task on each line",
		Help:        "Who does it, when it's due, a priority or how often it repeats can follow, with commas between them.",
		Columns:     "Task, Assigned to, Due date, Priority, Repeat, Notes",
		Placeholder: "Clean the fryer, Maria, tomorrow\nCount the drawer, daily",
		One:         "task", Many: "tasks",
		Example: [][]string{{"Task", "Assigned to", "Due date", "Priority", "Repeat", "Notes"}, {"", "Maria Lopez", "2026-12-31", "High", "Weekly", "Use the blue cloth"}},
	},
	services.ListCustomers: {
		Nav: "customers", Title: "Add several customers", Intro: "A name is enough. Nobody is contacted.",
		Label:       "One customer on each line",
		Help:        "A phone number, email or company can follow the name, with commas between them.",
		Columns:     "Name (or First name and Last name), Company, Phone, Email, Address, City, State, ZIP, Notes",
		Placeholder: "Maria Lopez, 555-123-4567\nJohn Smith, john@example.com, Smith Catering",
		One:         "customer", Many: "customers",
		Example: [][]string{{"Name", "Company", "Phone", "Email", "Address", "City", "State", "ZIP", "Notes"}, {"", "Smith Catering", "555-123-4567", "john@example.com", "1 Main St", "Garland", "Texas", "75040", ""}},
	},
	services.ListOrders: {
		Nav: "orders", Title: "Add several orders", Intro: "New orders to be paid later. For drafts or past orders from Shopify, use the pages below.",
		Label:       "One product on each line",
		Help:        "Write the customer, product and quantity, with commas between them. Lines for the same customer and day become one order.",
		Columns:     "Customer, Product or SKU, Quantity, Date, Order number, Notes",
		Placeholder: "Maria Lopez, Orange juice, 3\nMaria Lopez, Bagel, 12\nWalk-in, Coffee, 1",
		One:         "order", Many: "orders",
		Example: [][]string{{"Customer", "Product or SKU", "Quantity", "Date", "Order number", "Notes"}, {"", "Orange juice", "3", "2026-12-31", "101", "Leave at the counter"}},
	},
	services.ListShifts: {
		Nav: "staffs", Title: "Add a schedule", Intro: "Added as drafts. Your team sees them after you publish the week.",
		Label:       "One shift on each line, or a week's schedule",
		Help:        "Write who, the day and the hours, with commas between them. Or paste your week from a spreadsheet: names down the side, days across the top.",
		Columns:     "Staff, Monday to Sunday (or dates), Position. For a line per shift: Staff, Date, Start, End, Position, Notes",
		Placeholder: "Maria Lopez, Monday, 9am-5pm, Cashier\nSam King, Tuesday, 4pm-11pm",
		One:         "shift", Many: "shifts", AskWeek: true,
		Example: [][]string{{"Staff", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday", "Sunday", "Position"}, {"", "9am-5pm", "off", "9am-1pm, 5pm-9pm", "", "9am-5pm", "", "", "Cashier"}},
	},
	services.ListSuppliers: {
		Nav: "products", Title: "Add several suppliers", Intro: "A name is enough. Nobody is contacted.",
		Label:       "One supplier on each line",
		Help:        "A contact, phone number, email, website or payment terms can follow the name, with commas between them.",
		Columns:     "Supplier, Contact, Phone, Email, Payment terms, Lead time days, Notes, Kind, Address, Website, Account number",
		Placeholder: "Garland Beverage, 555-123-4567, Net 30\nFresh Bakery, orders@example.com",
		One:         "supplier", Many: "suppliers",
		Example: [][]string{{"Supplier", "Contact", "Phone", "Email", "Payment terms", "Lead time days", "Notes", "Kind", "Address", "Website", "Account number"},
			{"", "Ana Diaz", "555-123-4567", "orders@example.com", "Net 30", "7", "", "Stock", "12 Market St", "www.example.com", "A-1001"}},
	},
	services.ListExpenses: {
		Nav: "ledger", Title: "Add several expenses", Intro: "What you paid goes into your ledger as expenses. Sales and income can't be added here.",
		Label:       "One expense on each line",
		Help:        "Write the date, what it was and the amount, with commas between them.",
		Columns:     "Date, Category, Paid to, Description, Amount",
		Placeholder: "2026-12-01, Rent, 1500\n2026-12-03, Utilities, Water bill, 84.20",
		One:         "expense", Many: "expenses",
		Example: [][]string{{"Paid to", "Date", "Category", "Description", "Amount"}, {"", "2026-12-01", "Rent", "December rent", "1500.00"}},
	},
}

func listPage(kind string) render.ListImportView {
	v := listPages[kind]
	v.Kind = kind
	return v
}

func (h *ListImportHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	kind, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	if _, ok := listPages[kind]; !ok {
		http.NotFound(w, r)
		return
	}
	if acct, ok := AccountFrom(r.Context()); !ok || !acct.CanManageTeam() {
		http.Error(w, "Only an owner or administrator can add a list.", http.StatusForbidden)
		return
	}
	if h.Service == nil {
		w.Header().Set("Retry-After", "30")
		http.Error(w, "Database is unavailable right now. Please try again shortly.", http.StatusServiceUnavailable)
		return
	}
	switch {
	case strings.HasSuffix(r.URL.Path, "/template"):
		// The example row is marked, and is never added if it is left in.
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="aumkeeper-%s.csv"`, strings.ReplaceAll(listPages[kind].Many, " ", "-")))
		ex := listPages[kind].Example
		row := append([]string{services.ListTemplateRow}, ex[1][1:]...)
		cw := csv.NewWriter(w)
		_ = cw.WriteAll([][]string{ex[0], row})
	case r.Method == http.MethodGet || r.Method == http.MethodHead:
		v := listPage(kind)
		if v.AskWeek {
			week, err := time.Parse(time.DateOnly, r.URL.Query().Get("week"))
			if err != nil {
				week = h.Service.Today(r.Context())
			}
			v.Week = week.Format(time.DateOnly)
		}
		h.recent(r, &v)
		h.show(w, r, http.StatusOK, v)
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/undo"):
		h.undo(w, r, kind)
	case r.Method == http.MethodPost:
		h.post(w, r, kind, strings.HasSuffix(r.URL.Path, "/commit"))
	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	}
}

func (h *ListImportHandler) show(w http.ResponseWriter, r *http.Request, status int, v render.ListImportView) {
	h.Renderer.RenderStatus(w, status, "listimport", &render.RenderData{
		Title: v.Title, Page: v.Nav, Account: accountFor(r), ListImport: v,
	})
}

// recent adds the lists of the last 30 days, which can be undone. The page
// works without them.
func (h *ListImportHandler) recent(r *http.Request, v *render.ListImportView) {
	lists, err := h.Service.Repo.RecentLists(r.Context(), workspaceID(r), v.Kind, time.Now().AddDate(0, 0, -30), 5)
	if err != nil {
		log.Printf("❌ %s recent lists: %v", v.Kind, err)
		return
	}
	count := func(n int) string {
		if n == 1 {
			return "1 " + v.One
		}
		return fmt.Sprintf("%d %s", n, v.Many)
	}
	loc, asked := businessLocation(r), r.URL.Query().Get("undone")
	for _, l := range lists {
		p := render.ListImportPast{ID: l.ID, By: l.By, Count: count(l.Added), When: l.CreatedAt.In(loc).Format("Mon, Jan 2, 3:04 PM"),
			Warning: "This removes what the list added. Anything changed or used since stays."}
		if v.Kind == services.ListOrders {
			p.Warning = "This cancels the orders and puts their items back in stock. Orders that were changed, handed over or invoiced since stay."
		}
		if l.UndoneAt != nil {
			p.Undone = "Undone: " + count(l.Undone) + " removed."
			if v.Kind == services.ListOrders {
				p.Undone = "Undone: " + count(l.Undone) + " cancelled."
			}
			if l.Left > 0 {
				p.Undone += " " + count(l.Left) + " left, changed or used since."
			}
			if asked == strconv.FormatInt(l.ID, 10) {
				v.Notice = p.Undone
			}
		}
		v.Recent = append(v.Recent, p)
	}
}

func (h *ListImportHandler) undo(w http.ResponseWriter, r *http.Request, kind string) {
	id, err := strconv.ParseInt(r.PostFormValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	switch err := h.Service.Repo.UndoList(r.Context(), workspaceID(r), kind, id, actor(r)); {
	case err == nil:
		http.Redirect(w, r, fmt.Sprintf("/%s/import?undone=%d", kind, id), http.StatusSeeOther)
	case errors.Is(err, repository.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, repository.ErrNotManager):
		http.Error(w, "Only an owner or administrator can undo a list.", http.StatusForbidden)
	default:
		log.Printf("❌ %s list undo: %v", kind, err)
		v := listPage(kind)
		v.Problem = "Something went wrong, and nothing was undone. Please try again."
		h.recent(r, &v)
		h.show(w, r, http.StatusInternalServerError, v)
	}
}

func (h *ListImportHandler) post(w http.ResponseWriter, r *http.Request, kind string, commit bool) {
	const limit = services.MaxListBytes
	v := listPage(kind)
	r.Body = http.MaxBytesReader(w, r.Body, 3*limit)
	if err := r.ParseMultipartForm(3 * limit); err != nil {
		v.Problem = "The list could not be read, or it is too large. Split it and add one part at a time."
		h.show(w, r, http.StatusBadRequest, v)
		return
	}
	defer r.MultipartForm.RemoveAll()
	// What was typed can be shown again. A file is not: it can have private
	// columns in it.
	typed := r.PostFormValue("list")
	list := []byte(typed)
	if f, _, err := r.FormFile("file"); err == nil {
		data, err := io.ReadAll(io.LimitReader(f, limit+1))
		f.Close()
		if err != nil {
			v.Problem, v.List = "The file could not be read. Choose it again.", typed
			h.show(w, r, http.StatusBadRequest, v)
			return
		}
		if len(data) > 0 {
			if strings.TrimSpace(typed) != "" {
				v.Problem, v.List = "You typed a list and chose a file. Send one at a time: clear the list and choose the file again, or check the list now.", typed
				h.show(w, r, http.StatusUnprocessableEntity, v)
				return
			}
			list = data
		}
	}
	in := services.ListContext{Currency: businessCurrency(r), Leave: r.PostForm["leave"]}
	if as := r.PostForm["near_as"]; len(as) <= 20 && len(as) == len(r.PostForm["near_heading"]) {
		for i, h := range r.PostForm["near_heading"] {
			in.Near = append(in.Near, services.ListNear{Heading: h, As: as[i]})
		}
	}
	in.Day, _ = time.Parse(time.DateOnly, r.PostFormValue("day"))
	if v.AskWeek {
		in.Week, _ = time.Parse(time.DateOnly, r.PostFormValue("week"))
		if v.Week = r.PostFormValue("week"); in.Week.IsZero() {
			v.Week = ""
		}
	}
	if commit {
		h.commit(w, r, v, typed, list, in)
		return
	}

	plan, err := h.Service.Plan(r.Context(), workspaceID(r), kind, list, in)
	if err != nil {
		h.fail(w, r, v, typed, err, "Something went wrong, and nothing was saved. Please check the list again.")
		return
	}
	v.Checking, v.List, v.Removed, v.Day = true, plan.Text, plan.Removed, plan.Day.Format(time.DateOnly)
	v.Add, v.Skip, v.Fix, v.Rows = plan.Add, plan.Skip, plan.Fix, listImportRows(r, plan.Rows)
	v.Warn = strings.Join(plan.Warn, " ")
	if v.AskWeek {
		v.Week = plan.Week.Format(time.DateOnly)
		v.WeekLabel = plan.Week.Format("Mon, Jan 2") + " – " + plan.Week.AddDate(0, 0, 6).Format("Mon, Jan 2, 2006")
	}
	v.Headings, v.Ignored, v.Unread = plan.Headings, plan.Ignored, plan.Unread
	for _, n := range plan.Near {
		v.Near = append(v.Near, render.ListImportNear{Heading: n.Heading, As: n.As, CanLeave: n.CanLeave})
	}
	for _, u := range plan.Unclear {
		v.Unclear = append(v.Unclear, fmt.Sprintf("The columns “%s” could each be %s, so none of them was read. To use one, name it %s in your list and check it again.",
			strings.Join(u.Headings, "” and “"), u.As, u.As))
	}
	if kind == services.ListOrders {
		v.Money = "Prices come from your products, and items are taken out of stock. "
		// Named as the business names it: "Sales tax", "VAT" (#1339).
		tax := currency.TaxFor("", "", "")
		if acct, ok := AccountFrom(r.Context()); ok && acct.Workspace != nil {
			tax = acct.Workspace.Tax()
		}
		rate := strconv.FormatFloat(plan.TaxRate, 'f', -1, 64)
		switch {
		case plan.TaxRate > 0 && plan.TaxInclusive:
			v.Money += fmt.Sprintf("Prices include %s of %s%%.", tax.Inline(), rate)
		case plan.TaxRate > 0:
			v.Money += fmt.Sprintf("%s of %s%% is added.", tax.Label(), rate)
		default:
			v.Money += "No " + tax.Inline() + " is added, because no tax rate is set."
		}
	}
	h.show(w, r, http.StatusOK, v)
}

func (h *ListImportHandler) commit(w http.ResponseWriter, r *http.Request, v render.ListImportView, typed string, list []byte, in services.ListContext) {
	res, err := h.Service.Add(r.Context(), workspaceID(r), v.Kind, list, in, actor(r))
	if err != nil {
		h.fail(w, r, v, typed, err, "Something went wrong, and some of the list may not have been added. Check it again: anything already added is skipped.")
		return
	}
	log.Printf("✅ %s list: %d added, %d to fix", v.Kind, res.Added, len(res.Left))
	if len(res.Left) > 0 {
		v.Checking, v.Done, v.Problem = true, true, "These lines were not saved. Correct them below."
		v.Already = res.Already
		v.Added, v.Fix, v.Rows, v.List, v.Removed = res.Added, len(res.Left), listImportRows(r, res.Left), res.Text, res.Removed
		h.show(w, r, http.StatusOK, v)
		return
	}
	to := fmt.Sprintf("/%s?list=%d-%d", v.Kind, res.Added, res.Already)
	if v.AskWeek {
		to += "&week=" + url.QueryEscape(v.Week)
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// listNotice says how many were saved, after adding a list, or "".
func listNotice(r *http.Request, kind string) string {
	a, b, ok := strings.Cut(r.URL.Query().Get("list"), "-")
	added, err1 := strconv.Atoi(a)
	already, err2 := strconv.Atoi(b)
	if !ok || err1 != nil || err2 != nil || added < 0 || already < 0 || added > 10000 || already > 10000 {
		return ""
	}
	v, were := listPages[kind], func(n int) string {
		if n == 1 {
			return "1 " + listPages[kind].One + " was"
		}
		return fmt.Sprintf("%d %s were", n, listPages[kind].Many)
	}
	out := were(added) + " added."
	if added == 0 {
		out = "No new " + v.Many + " were added."
	} else {
		out += " You can undo it on the page where you added the list."
	}
	if already > 0 {
		out += " " + were(already) + " already there, and not added again."
	}
	return out
}

func (h *ListImportHandler) fail(w http.ResponseWriter, r *http.Request, v render.ListImportView, typed string, err error, otherwise string) {
	v.List = typed
	if errors.Is(err, services.ErrList) {
		v.Problem = err.Error()
		h.show(w, r, http.StatusUnprocessableEntity, v)
		return
	}
	log.Printf("❌ %s list error: %v", v.Kind, err)
	v.Problem = otherwise
	h.show(w, r, http.StatusInternalServerError, v)
}

func listImportRows(r *http.Request, rows []services.ListRow) []render.ListImportRow {
	label := map[string]string{services.ListAdd: "Will add", services.ListSkip: "Skipped", services.ListFix: "Needs a fix"}
	cur := businessCurrency(r)
	out := make([]render.ListImportRow, 0, len(rows))
	for _, l := range rows {
		details := slices.DeleteFunc(slices.Clone(l.Details), func(d string) bool { return d == "" })
		total := ""
		if l.HasTotal {
			total = cur.Cents(l.Total)
		}
		out = append(out, render.ListImportRow{
			Total: total,
			Line:  l.Line, Name: l.Name, Details: strings.Join(details, " · "), Label: label[l.Outcome], Reason: l.Reason, Notes: l.Notes,
		})
	}
	return out
}
