package handlers

import (
	"errors"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// SupportHandler serves support cases (#460):
//
//	GET  /support                       cases (?show=open|mine|resolved|all, ?customer=, ?order=)
//	GET  /support/new                   open a case for ?customer= or ?order=
//	POST /support                       open the case
//	GET  /support/{id}                  one case with its history
//	POST /support/{id}/notes            add a private note
//	POST /support/{id}/assign           set the owner and due date (owners and admins)
//	POST /support/{id}/status           mark waiting on the customer or back to open (owners and admins)
//	POST /support/{id}/resolve          resolve with what was done (owners and admins)
//	POST /support/{id}/reopen           reopen a resolved case (owners and admins)
//
// Who may do what: any signed-in member of the workspace can see cases, open
// one and add a note. Owners and admins also assign, resolve and reopen. A
// PIN sign-in on a store device reaches nothing here. Notes are staff-only:
// no customer page, document or email reads them. Resolving a case records
// the result and changes nothing else: no order, payment, ledger or stock
// row, and nothing is sent to the customer.
type SupportHandler struct {
	Renderer *render.Renderer
	Support  repository.SupportRepository // nil when no database is configured
}

func NewSupportHandler(r *render.Renderer, s repository.SupportRepository) *SupportHandler {
	return &SupportHandler{Renderer: r, Support: s}
}

var supportNotices = map[string]string{
	"opened":   "Case opened.",
	"note":     "Note added. Only your team can see it.",
	"assigned": "Owner and due date saved.",
	"waiting":  "Marked waiting on the customer.",
	"open":     "Marked open again.",
	"resolved": "Case resolved. Nothing else was changed: no refund, credit or stock movement was made.",
	"reopened": "Case reopened. Its history is kept.",
}

var supportErrors = map[string]string{
	"forbidden":   "Only owners and admins can do that.",
	"invalid":     "Check what you entered. The summary and what was done are required, and each can be up to 2,000 characters.",
	"missing":     "That case, customer or sale isn't in this business.",
	"resolved":    "This case is already resolved, so nothing changed.",
	"notresolved": "This case isn't resolved.",
	"failed":      "Something went wrong. Please try again.",
}

var supportKindLabels = map[string]string{
	domain.SupportQuestion: "Question", domain.SupportComplaint: "Complaint",
	domain.SupportReturn: "Return", domain.SupportWarranty: "Warranty",
}

var supportStatusLabels = map[string]string{
	domain.SupportOpen: "Open", domain.SupportWaiting: "Waiting on customer", domain.SupportResolved: "Resolved",
}

var supportEventLabels = map[string]string{
	"opened": "Opened", "note": "Note", "assigned": "Owner changed to", "due": "Due date set to",
	"waiting": "Marked waiting on the customer", "resumed": "Marked open again",
	"resolved": "Resolved", "reopened": "Reopened",
}

func (h *SupportHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	acct, ok := AccountFrom(r.Context())
	if !ok || acct.Workspace == nil || acct.IsStore() {
		http.Error(w, "Sign in to a workspace to use support cases.", http.StatusForbidden)
		return
	}
	if h.Support == nil {
		http.Error(w, "Support cases need the database.", http.StatusServiceUnavailable)
		return
	}
	switch r.Pattern {
	case "GET /support":
		h.list(w, r, acct)
	case "GET /support/new":
		h.form(w, r, acct)
	case "POST /support":
		h.open(w, r, acct)
	case "GET /support/{id}":
		h.show(w, r, acct)
	case "POST /support/{id}/notes":
		h.note(w, r, acct)
	case "POST /support/{id}/assign", "POST /support/{id}/status", "POST /support/{id}/resolve", "POST /support/{id}/reopen":
		if !acct.CanManageTeam() {
			http.Error(w, "Only owners and admins can do that.", http.StatusForbidden)
			return
		}
		h.manage(w, r, acct)
	default:
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	}
}

func supportCaseID(r *http.Request) int {
	id, _ := strconv.Atoi(r.PathValue("id"))
	return id
}

func supportRedirect(w http.ResponseWriter, r *http.Request, path string, kv ...string) {
	q := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		q.Set(kv[i], kv[i+1])
	}
	to := path
	if len(q) > 0 {
		to += "?" + q.Encode()
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

// supportFail redirects to back with the message for err.
func supportFail(w http.ResponseWriter, r *http.Request, back string, err error) {
	code := "failed"
	switch {
	case errors.Is(err, repository.ErrSupportForbidden):
		code = "forbidden"
	case errors.Is(err, repository.ErrSupportInvalid):
		code = "invalid"
	case errors.Is(err, repository.ErrNotFound):
		code = "missing"
	case errors.Is(err, repository.ErrSupportResolved):
		code = "resolved"
	case errors.Is(err, repository.ErrSupportNotResolved):
		code = "notresolved"
	default:
		log.Println("❌ Support case error:", err)
	}
	supportRedirect(w, r, back, "err", code)
}

func supportRow(c domain.SupportCase, today time.Time) render.SupportRow {
	row := render.SupportRow{
		ID: c.ID, CustomerID: c.CustomerID, Customer: c.CustomerName, OrderID: c.OrderID, OrderCode: c.OrderCode(),
		Kind: c.Kind, KindLabel: supportKindLabels[c.Kind], Subject: c.Subject, Details: c.Details,
		Status: c.Status, StatusLabel: supportStatusLabels[c.Status], Assignee: c.AssigneeName,
		Resolution: c.Resolution, ResolvedBy: c.ResolvedByName, Reopened: c.ReopenedCount,
		OpenedOn: c.CreatedAt.In(today.Location()).Format("Jan 2, 2006"), OpenedBy: c.OpenedByName,
		Resolved: c.Status == domain.SupportResolved, Waiting: c.Status == domain.SupportWaiting,
		Open: c.IsOpen(),
	}
	if c.Due != nil {
		row.Due = c.Due.Format("Jan 2, 2006")
		row.Overdue = row.Open && c.Due.Format("2006-01-02") < today.Format("2006-01-02")
	}
	if c.ResolvedAt != nil {
		row.ResolvedOn = c.ResolvedAt.In(today.Location()).Format("Jan 2, 2006")
	}
	return row
}

func supportToday(r *http.Request) time.Time {
	return time.Now().In(businessLocation(r))
}

// businessLocation is the signed-in business's time zone. The server runs
// in UTC, so a stored time is moved to it before it is shown (#1451).
func businessLocation(r *http.Request) *time.Location {
	return config.BusinessLocation(r.Context(), time.UTC)
}

func (h *SupportHandler) page(r *http.Request, title string, v render.SupportView) *render.RenderData {
	return &render.RenderData{
		Account: accountFor(r), Title: title, Description: "Customer complaints, questions and warranty cases",
		Page: "support", Support: v,
	}
}

func (h *SupportHandler) list(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	q := r.URL.Query()
	v := render.SupportView{
		Mode: "list", Notice: supportNotices[q.Get("msg")], Error: supportErrors[q.Get("err")],
		CanManage: acct.CanManageTeam(), Filter: q.Get("show"),
	}
	f := repository.SupportFilter{Status: "open"}
	switch v.Filter {
	case "mine":
		f.AssigneeID = acct.User.ID
	case domain.SupportResolved, "all":
		f.Status = v.Filter
	default:
		v.Filter = "open"
	}
	f.CustomerID, _ = strconv.Atoi(q.Get("customer"))
	f.OrderID, _ = strconv.Atoi(q.Get("order"))
	v.CustomerID = f.CustomerID
	ws := acct.Workspace.ID
	if f.CustomerID > 0 {
		if _, name, _, err := h.Support.Link(r.Context(), ws, f.CustomerID, 0); err == nil {
			v.CustomerName = name
		}
	}
	cases, err := h.Support.List(r.Context(), ws, f)
	if err != nil {
		log.Println("❌ Support list:", err)
		v.Unavailable = true
	}
	today := supportToday(r)
	for _, c := range cases {
		row := supportRow(c, today)
		if row.Open {
			v.OpenCount++
		}
		v.Rows = append(v.Rows, row)
	}
	h.Renderer.OK(w, "support", h.page(r, "Support cases", v))
}

func supportKindOptions() []render.SupportOption {
	var out []render.SupportOption
	for _, k := range domain.SupportKinds {
		out = append(out, render.SupportOption{Value: k, Label: supportKindLabels[k]})
	}
	return out
}

func (h *SupportHandler) form(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	q := r.URL.Query()
	customerID, _ := strconv.Atoi(q.Get("customer"))
	orderID, _ := strconv.Atoi(q.Get("order"))
	v := render.SupportView{Mode: "new", Error: supportErrors[q.Get("err")], Kinds: supportKindOptions(), FormKind: domain.SupportQuestion}
	cid, name, number, err := h.Support.Link(r.Context(), acct.Workspace.ID, customerID, orderID)
	switch {
	case errors.Is(err, repository.ErrNotFound), errors.Is(err, repository.ErrSupportInvalid):
		// Cases start from a customer or a sale.
		supportRedirect(w, r, "/support", "err", "missing")
		return
	case err != nil:
		log.Println("❌ Support form:", err)
		supportRedirect(w, r, "/support", "err", "failed")
		return
	}
	v.FormCustomerID, v.CustomerName = cid, name
	if orderID > 0 {
		v.FormOrderID, v.FormOrderCode = orderID, domain.Order{Number: number}.Code()
	}
	h.Renderer.OK(w, "support", h.page(r, "Open a support case", v))
}

func parseSupportDue(s string) (*time.Time, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, true
	}
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		return nil, false
	}
	return &t, true
}

func (h *SupportHandler) open(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	customerID, _ := strconv.Atoi(r.PostFormValue("customer"))
	orderID, _ := strconv.Atoi(r.PostFormValue("order"))
	due, ok := parseSupportDue(r.PostFormValue("due"))
	back := "/support/new?" + url.Values{"customer": {strconv.Itoa(customerID)}, "order": {strconv.Itoa(orderID)}}.Encode()
	if !ok {
		supportRedirect(w, r, back, "err", "invalid")
		return
	}
	id, err := h.Support.Open(r.Context(), acct.Workspace.ID, acct.User.ID, repository.SupportOpen{
		CustomerID: customerID, OrderID: orderID, Kind: r.PostFormValue("kind"),
		Subject: r.PostFormValue("subject"), Details: r.PostFormValue("details"), Due: due,
	})
	if err != nil {
		supportFail(w, r, back, err)
		return
	}
	supportRedirect(w, r, "/support/"+strconv.Itoa(id), "msg", "opened")
}

func (h *SupportHandler) show(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	id := supportCaseID(r)
	ws := acct.Workspace.ID
	c, events, err := h.Support.Get(r.Context(), ws, id)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		log.Println("❌ Support case:", err)
		http.Error(w, "The case could not be loaded. Please try again.", http.StatusInternalServerError)
		return
	}
	q := r.URL.Query()
	v := render.SupportView{
		Mode: "detail", Notice: supportNotices[q.Get("msg")], Error: supportErrors[q.Get("err")],
		CanManage: acct.CanManageTeam(), Case: supportRow(c, supportToday(r)),
	}
	if c.Due != nil {
		v.DueValue = c.Due.Format("2006-01-02")
	}
	for _, e := range events {
		v.Events = append(v.Events, render.SupportEventRow{
			Kind: e.Kind, Label: supportEventLabels[e.Kind], Body: e.Body, Who: e.ActorName,
			When: e.CreatedAt.In(config.BusinessLocation(r.Context(), time.UTC)).Format("Jan 2, 2006 3:04 PM"), IsNote: e.Kind == "note",
		})
	}
	if v.CanManage && c.IsOpen() {
		people, err := h.Support.People(r.Context(), ws)
		if err != nil {
			log.Println("❌ Support people:", err)
		}
		for _, p := range people {
			v.People = append(v.People, render.SupportPersonRow{UserID: p.UserID, Name: p.Name, Selected: p.UserID == c.AssigneeID})
		}
	}
	h.Renderer.OK(w, "support", h.page(r, c.Subject, v))
}

func (h *SupportHandler) note(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	id := supportCaseID(r)
	back := "/support/" + strconv.Itoa(id)
	if err := h.Support.AddNote(r.Context(), acct.Workspace.ID, acct.User.ID, id, r.PostFormValue("body")); err != nil {
		supportFail(w, r, back, err)
		return
	}
	supportRedirect(w, r, back, "msg", "note")
}

func (h *SupportHandler) manage(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	id := supportCaseID(r)
	back := "/support/" + strconv.Itoa(id)
	ws, user := acct.Workspace.ID, acct.User.ID
	var err error
	msg := ""
	switch r.Pattern {
	case "POST /support/{id}/assign":
		assignee, _ := strconv.Atoi(r.PostFormValue("assignee"))
		due, ok := parseSupportDue(r.PostFormValue("due"))
		if !ok || assignee < 0 {
			err = repository.ErrSupportInvalid
			break
		}
		err, msg = h.Support.Assign(r.Context(), ws, user, id, assignee, due), "assigned"
	case "POST /support/{id}/status":
		waiting := r.PostFormValue("status") == domain.SupportWaiting
		if !waiting && r.PostFormValue("status") != domain.SupportOpen {
			err = repository.ErrSupportInvalid
			break
		}
		err, msg = h.Support.SetWaiting(r.Context(), ws, user, id, waiting), map[bool]string{true: "waiting", false: "open"}[waiting]
	case "POST /support/{id}/resolve":
		err, msg = h.Support.Resolve(r.Context(), ws, user, id, r.PostFormValue("resolution")), "resolved"
	case "POST /support/{id}/reopen":
		err, msg = h.Support.Reopen(r.Context(), ws, user, id, r.PostFormValue("reason")), "reopened"
	}
	if err != nil {
		supportFail(w, r, back, err)
		return
	}
	supportRedirect(w, r, back, "msg", msg)
}
