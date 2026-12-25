package handlers

import (
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

// ListImportHandler adds many tasks, customers or orders at once
// (/tasks/import, /customers/import, /orders/import): paste a list or choose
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
	},
	services.ListCustomers: {
		Nav: "customers", Title: "Add several customers", Intro: "A name is enough. Nobody is contacted.",
		Label:       "One customer on each line",
		Help:        "A phone number, email or company can follow the name, with commas between them.",
		Columns:     "Name (or First name and Last name), Company, Phone, Email, Address, City, State, ZIP, Notes",
		Placeholder: "Maria Lopez, 555-123-4567\nJohn Smith, john@example.com, Smith Catering",
		One:         "customer", Many: "customers",
	},
	services.ListOrders: {
		Nav: "orders", Title: "Add several orders", Intro: "New orders to be paid later. For past sales, don't use this page.",
		Label:       "One product on each line",
		Help:        "Write the customer, product and quantity, with commas between them. Lines for the same customer and day become one order.",
		Columns:     "Customer, Product or SKU, Quantity, Date, Order number, Notes",
		Placeholder: "Maria Lopez, Orange juice, 3\nMaria Lopez, Bagel, 12\nWalk-in, Coffee, 1",
		One:         "order", Many: "orders",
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
	case r.Method == http.MethodGet || r.Method == http.MethodHead:
		h.show(w, r, http.StatusOK, listPage(kind))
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
	day, _ := time.Parse(time.DateOnly, r.PostFormValue("day"))
	if commit {
		h.commit(w, r, v, typed, list, day)
		return
	}

	plan, err := h.Service.Plan(r.Context(), workspaceID(r), kind, list, day)
	if err != nil {
		h.fail(w, r, v, typed, err, "Something went wrong, and nothing was saved. Please check the list again.")
		return
	}
	v.Checking, v.List, v.Removed, v.Day = true, plan.Text, plan.Removed, plan.Day.Format(time.DateOnly)
	v.Add, v.Skip, v.Fix, v.Rows = plan.Add, plan.Skip, plan.Fix, listImportRows(r, plan.Rows)
	v.Headings, v.Ignored, v.Unread = plan.Headings, plan.Ignored, plan.Unread
	if kind == services.ListOrders {
		v.Money = "Prices come from your products, and items are taken out of stock. "
		if plan.TaxRate > 0 {
			v.Money += fmt.Sprintf("Sales tax of %s%% is added.", strconv.FormatFloat(plan.TaxRate, 'f', -1, 64))
		} else {
			v.Money += "No sales tax is added, because no tax rate is set."
		}
	}
	h.show(w, r, http.StatusOK, v)
}

func (h *ListImportHandler) commit(w http.ResponseWriter, r *http.Request, v render.ListImportView, typed string, list []byte, day time.Time) {
	res, err := h.Service.Add(r.Context(), workspaceID(r), v.Kind, list, day, actor(r))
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
	http.Redirect(w, r, fmt.Sprintf("/%s?list=%d-%d", v.Kind, res.Added, res.Already), http.StatusSeeOther)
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
