package handlers

// The list of suppliers and one supplier's page (#1731). PurchasingHandler
// routes here; who may read and change is decided there.

import (
	"cmp"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// overviewSuppliers is how many suppliers the purchasing page lists; the
// template shows the same number.
const overviewSuppliers = 10

// supplierOrderLimit is how many orders a supplier's page lists.
const supplierOrderLimit = 50

var supplierKindLabel = map[string]string{
	repository.SupplierKindInventory:    "Stock for sale",
	repository.SupplierKindNonInventory: "Running costs",
	repository.SupplierKindBoth:         "Stock and running costs",
}

var supplierNotices = map[string]string{
	"added":           "Supplier added. Add the rest any time.",
	"saved":           "Changes saved.",
	"archived":        "Supplier archived. Its orders and bills are kept.",
	"restored":        "Supplier restored.",
	"contact-added":   "Contact added.",
	"contact-saved":   "Contact saved.",
	"contact-removed": "Contact removed.",
}

// supplierMessage is what to say when a supplier's details are refused, or
// "" for any other error.
func supplierMessage(err error) string {
	switch {
	case errors.Is(err, repository.ErrSupplierName):
		return "Give the supplier a name."
	case errors.Is(err, repository.ErrSupplierExists):
		return "You already have a supplier with that name."
	case errors.Is(err, repository.ErrSupplierText):
		return "One of the supplier's details is too long, or the lead time is over 365 days."
	case errors.Is(err, repository.ErrSupplierKind):
		return "Choose what you buy from this supplier."
	}
	return ""
}

// supplierInput reads the supplier form. ok is false when the lead time is
// not a whole number.
func supplierInput(r *http.Request) (in repository.SupplierInput, ok bool) {
	in = repository.SupplierInput{
		Name: r.PostFormValue("name"), ContactName: r.PostFormValue("contact"), Email: r.PostFormValue("email"),
		Phone: r.PostFormValue("phone"), Terms: r.PostFormValue("terms"), Notes: r.PostFormValue("notes"),
		Kind: r.PostFormValue("kind"), Address: r.PostFormValue("address"), Website: r.PostFormValue("website"),
		AccountNumber: r.PostFormValue("accountNumber"),
	}
	lead := strings.TrimSpace(r.PostFormValue("leadDays"))
	if lead == "" {
		return in, true
	}
	n, err := strconv.Atoi(lead)
	in.LeadTimeDays = n
	return in, err == nil
}

func supplierRedirect(w http.ResponseWriter, r *http.Request, id int64, done string) {
	http.Redirect(w, r, fmt.Sprintf("%s/suppliers/%d?done=%s", PurchasingPath, id, done), http.StatusSeeOther)
}

func (h *PurchasingHandler) supplierList(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	page, _ := strconv.Atoi(q.Get("page"))
	f := repository.SupplierFilter{Search: strings.TrimSpace(q.Get("q")), Kind: q.Get("kind"), Page: page,
		Owed: q.Get("owed") == "1", Archived: q.Get("archived") == "1", ByOwed: q.Get("sort") == "owed"}
	if !repository.ValidSupplierKind(f.Kind) {
		f.Kind = ""
	}
	list, err := repository.SearchSuppliers(r.Context(), h.Pool, workspaceID(r), f)
	if err != nil {
		log.Println("❌ Purchasing suppliers:", err)
		http.Error(w, "Your suppliers are unavailable right now. Please try again.", http.StatusInternalServerError)
		return
	}
	cur := businessCurrency(r)
	account, _ := AccountFrom(r.Context())
	v := render.SupplierListView{TaxForms: account.Role == domain.RoleOwner && taxFormsEnabled(), Notice: listNotice(r, services.ListSuppliers), Search: f.Search, Kind: f.Kind,
		Owed: f.Owed, Archived: f.Archived, Filtered: f.Search != "" || f.Kind != "" || f.Owed || f.Archived,
		Total: list.Total, Page: list.Page, Pages: list.Pages}
	if f.ByOwed {
		v.Sort = "owed"
	}
	for _, s := range list.Rows {
		v.Rows = append(v.Rows, render.SupplierListRow{ID: s.ID, Name: s.Name, Contact: s.ContactName, Phone: s.Phone,
			Kind: supplierKindLabel[s.Kind], OnOrder: signedAmount(cur, s.Balance.OnOrderCents),
			Unbilled: signedAmount(cur, s.Balance.UnbilledReceivedCents), Owed: signedAmount(cur, s.Balance.OwedCents),
			OwesSomething: s.Balance.OwedCents > 0, Archived: s.Archived})
	}
	to := func(page int) string {
		u := url.Values{"page": {strconv.Itoa(page)}}
		for _, k := range []string{"q", "kind", "owed", "archived", "sort"} {
			if s := q.Get(k); s != "" {
				u.Set(k, s)
			}
		}
		return PurchasingPath + "/suppliers?" + u.Encode()
	}
	if list.Page > 1 {
		v.Prev = to(list.Page - 1)
	}
	if list.Page < list.Pages {
		v.Next = to(list.Page + 1)
	}
	w.Header().Set("Cache-Control", "private, no-store")
	h.Renderer.RenderStatus(w, http.StatusOK, "supplier_list", &render.RenderData{
		Account: accountFor(r), Title: "Suppliers", Description: "Find a supplier and see what is owed", Page: "products", SupplierList: v,
	})
}

// supplierProblem is a refused change and what was typed, so it isn't lost.
type supplierProblem struct {
	message string
	form    *repository.SupplierInput
	lead    string // the lead time as typed
	contact *repository.SupplierContactInput
	// contactID is the contact being changed, 0 when adding.
	contactID int64
}

func (h *PurchasingHandler) supplierPage(w http.ResponseWriter, r *http.Request, id int64, status int, problem supplierProblem) {
	ctx, ws, cur := r.Context(), workspaceID(r), businessCurrency(r)
	s, err := repository.GetSupplier(ctx, h.Pool, ws, id)
	if errors.Is(err, repository.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	var contacts []repository.SupplierContact
	var orders []repository.SupplierOrder
	var bills []repository.SupplierBill
	var balances map[int64]repository.SupplierBalance
	var duplicates []repository.SupplierDuplicate
	if err == nil {
		contacts, err = repository.SupplierContacts(ctx, h.Pool, ws, id)
	}
	if err == nil {
		orders, err = repository.SupplierOrders(ctx, h.Pool, ws, id, supplierOrderLimit+1)
	}
	if err == nil {
		bills, err = repository.SupplierBills(ctx, h.Pool, ws, id)
	}
	if err == nil {
		balances, err = repository.SupplierBalancesFor(ctx, h.Pool, ws, []int64{id})
	}
	if err == nil {
		duplicates, err = repository.PossibleSupplierDuplicates(ctx, h.Pool, ws, s)
	}
	if err != nil {
		log.Println("❌ Purchasing supplier page:", err)
		http.Error(w, "This supplier is unavailable right now. Please try again.", http.StatusInternalServerError)
		return
	}
	loc := config.BusinessLocation(ctx, h.Location)
	b := balances[id]
	v := render.SupplierPageView{Error: problem.message, Notice: supplierNotices[r.URL.Query().Get("done")], Token: newFormToken(),
		ID: s.ID, Name: s.Name, Kind: supplierKindLabel[s.Kind], Archived: s.Archived,
		Facts: supplierFacts(s), Missing: supplierMissing(s, contacts),
		OnOrder: signedAmount(cur, b.OnOrderCents), Unbilled: signedAmount(cur, b.UnbilledReceivedCents),
		Owed: signedAmount(cur, b.OwedCents), OwesSomething: b.OwedCents > 0}
	v.Form = render.SupplierForm{Name: s.Name, Kind: s.Kind, Contact: s.ContactName, Phone: s.Phone, Email: s.Email,
		Address: s.Address, Website: s.Website, AccountNumber: s.AccountNumber, Terms: s.Terms, Notes: s.Notes}
	if s.LeadTimeDays > 0 {
		v.Form.LeadDays = strconv.Itoa(s.LeadTimeDays)
	}
	if in := problem.form; in != nil {
		v.FormOpen = true
		v.Form = render.SupplierForm{Name: in.Name, Kind: in.Kind, Contact: in.ContactName, Phone: in.Phone, Email: in.Email,
			Address: in.Address, Website: in.Website, AccountNumber: in.AccountNumber, Terms: in.Terms, Notes: in.Notes, LeadDays: problem.lead}
	}
	var typed render.SupplierContactRow
	if c := problem.contact; c != nil {
		typed = render.SupplierContactRow{ID: problem.contactID, Name: c.Name, Role: c.Role, Phone: c.Phone, Email: c.Email, Notes: c.Notes, Open: true}
		if typed.ID == 0 {
			v.NewContact = typed
		}
	}
	for _, c := range contacts {
		row := render.SupplierContactRow{ID: c.ID, Name: c.Name, Role: c.Role, Phone: c.Phone, Email: c.Email, Notes: c.Notes}
		if typed.Open && typed.ID == c.ID {
			row = typed
		}
		v.Contacts = append(v.Contacts, row)
	}
	if len(orders) > supplierOrderLimit {
		orders, v.MoreOrders = orders[:supplierOrderLimit], true
	}
	for _, o := range orders {
		v.Orders = append(v.Orders, render.PurchaseOrderRow{ID: o.ID, Label: repository.PurchaseOrder{Number: o.Number}.Label(),
			Status: poStatusLabel[o.Status], StatusClass: o.Status, Total: signedAmount(cur, o.OrderedCents),
			Outstanding: o.Outstanding, Created: o.CreatedAt.In(loc).Format("Jan 2, 2006")})
	}
	for _, bill := range bills {
		v.Bills = append(v.Bills, render.SupplierBillRow{OrderID: bill.POID, Order: repository.PurchaseOrder{Number: bill.PONumber}.Label(),
			Invoice: bill.InvoiceRef, BilledOn: bill.BilledOn.Format("Jan 2, 2006"), Amount: signedAmount(cur, bill.Cents),
			Owed: signedAmount(cur, bill.OwedCents), Open: bill.OwedCents > 0})
	}
	for _, d := range duplicates {
		same := d.Same[0]
		if n := len(d.Same); n > 1 {
			same = strings.Join(d.Same[:n-1], ", ") + " and " + d.Same[n-1]
		}
		v.Duplicates = append(v.Duplicates, render.SupplierDuplicateRow{ID: d.Supplier.ID, Name: d.Supplier.Name, Same: same})
	}
	w.Header().Set("Cache-Control", "private, no-store")
	h.Renderer.RenderStatus(w, status, "supplier_page", &render.RenderData{
		Account: accountFor(r), Title: s.Name, Description: "Supplier details, contacts, orders and bills", Page: "products", Supplier: v,
	})
}

// supplierFacts are the details that have been filled in.
func supplierFacts(s repository.Supplier) []render.SupplierFact {
	var out []render.SupplierFact
	add := func(f render.SupplierFact) {
		if f.Value != "" {
			out = append(out, f)
		}
	}
	add(render.SupplierFact{Label: "Contact", Value: s.ContactName})
	add(render.SupplierFact{Label: "Phone", Value: s.Phone, Tel: true})
	add(render.SupplierFact{Label: "Email", Value: s.Email, Mail: true})
	add(render.SupplierFact{Label: "Address", Value: s.Address})
	// Only a web address is made a link.
	site := ""
	if l := strings.ToLower(s.Website); strings.HasPrefix(l, "https://") || strings.HasPrefix(l, "http://") {
		site = s.Website
	} else if strings.HasPrefix(l, "www.") {
		site = "https://" + s.Website
	}
	add(render.SupplierFact{Label: "Website", Value: s.Website, Web: site})
	add(render.SupplierFact{Label: "Your account number with them", Value: s.AccountNumber})
	add(render.SupplierFact{Label: "Payment terms", Value: s.Terms})
	if s.LeadTimeDays > 0 {
		add(render.SupplierFact{Label: "Days to deliver", Value: strconv.Itoa(s.LeadTimeDays)})
	}
	add(render.SupplierFact{Label: "Notes", Value: s.Notes})
	return out
}

// supplierMissing names the useful details nobody has added yet. A contact
// counts for the name, phone and email.
func supplierMissing(s repository.Supplier, contacts []repository.SupplierContact) string {
	name, phone, email := s.ContactName, s.Phone, s.Email
	for _, c := range contacts {
		name, phone, email = cmp.Or(name, c.Name), cmp.Or(phone, c.Phone), cmp.Or(email, c.Email)
	}
	var missing []string
	for _, m := range []struct {
		label string
		empty bool
	}{
		{"a contact", name == ""}, {"phone", phone == ""}, {"email", email == ""}, {"address", s.Address == ""},
		{"your account number", s.AccountNumber == ""}, {"payment terms", s.Terms == ""},
		// Only stock is waited for.
		{"days to deliver", s.LeadTimeDays == 0 && s.Kind != repository.SupplierKindNonInventory},
	} {
		if m.empty {
			missing = append(missing, m.label)
		}
	}
	return strings.Join(missing, ", ")
}

// changeSupplier handles the forms of a supplier's page.
func (h *PurchasingHandler) changeSupplier(w http.ResponseWriter, r *http.Request, acct domain.Account, id int64) {
	ctx, ws := r.Context(), workspaceID(r)
	contact := repository.SupplierContactInput{Name: r.PostFormValue("name"), Role: r.PostFormValue("role"),
		Phone: r.PostFormValue("phone"), Email: r.PostFormValue("email"), Notes: r.PostFormValue("notes")}
	contactID, _ := strconv.ParseInt(r.PostFormValue("contactId"), 10, 64)
	var problem supplierProblem
	var done string
	var err error
	switch r.PostFormValue("action") {
	case "save":
		in, ok := supplierInput(r)
		problem.form, problem.lead = &in, r.PostFormValue("leadDays")
		if !ok {
			// An unknown supplier is still not found.
			problem.message = "Enter the lead time as a whole number of days, or leave it blank."
			h.supplierPage(w, r, id, http.StatusBadRequest, problem)
			return
		}
		done, err = "saved", repository.UpdateSupplier(ctx, h.Pool, ws, id, in, acct.User)
	case "restore":
		done, err = "restored", repository.RestoreSupplier(ctx, h.Pool, ws, id, acct.User)
	case "contact-add":
		problem.contact = &contact
		done, err = "contact-added", repository.AddSupplierContact(ctx, h.Pool, ws, id, contact, poFormKey(r), acct.User)
	case "contact-save":
		problem.contact, problem.contactID = &contact, contactID
		done, err = "contact-saved", repository.UpdateSupplierContact(ctx, h.Pool, ws, id, contactID, contact, acct.User)
	case "contact-remove":
		done, err = "contact-removed", repository.RemoveSupplierContact(ctx, h.Pool, ws, id, contactID, acct.User)
	default:
		h.supplierPage(w, r, id, http.StatusBadRequest, supplierProblem{message: "Choose what to do with this supplier."})
		return
	}
	status := http.StatusBadRequest
	switch {
	case err == nil:
		supplierRedirect(w, r, id, done)
		return
	case errors.Is(err, repository.ErrNotFound):
		http.NotFound(w, r)
		return
	case errors.Is(err, repository.ErrNotManager):
		http.Error(w, "Only the workspace owner or an admin can manage purchasing.", http.StatusForbidden)
		return
	case errors.Is(err, repository.ErrSupplierExists):
		status, problem.message = http.StatusConflict, supplierMessage(err)
		if done == "restored" {
			problem.message = "Another supplier has that name now. Change one of the names, then restore."
		}
	case errors.Is(err, repository.ErrContactName):
		problem.message = "Give the contact a name."
	case errors.Is(err, repository.ErrContactText):
		problem.message = "One of the contact's details is too long."
	case errors.Is(err, repository.ErrPOKey):
		problem.message = "This form expired. Please add the contact again."
	case supplierMessage(err) != "":
		problem.message = supplierMessage(err)
	default:
		log.Println("❌ Purchasing change supplier:", err)
		status, problem.message = http.StatusInternalServerError, "That could not be saved. Please try again."
	}
	h.supplierPage(w, r, id, status, problem)
}
