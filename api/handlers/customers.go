package handlers

import (
	"errors"
	"fmt"
	"html/template"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// CustomersHandler serves the customer list (/customers), the add form
// (/addcustomer), the edit form (/customers/{id}/edit) and deleting
// (POST /customers/{id}/delete).
type CustomersHandler struct {
	Renderer *render.Renderer
	Service  *services.CustomerService // nil when no database is configured
	// Docs, when set, shows wholesale customers' resale certificate status.
	Docs *services.CustomerDocService
	// Statements, when set, serves /customers/{id}/statement.
	Statements   repository.CommerceDB
	StatementLoc *time.Location
}

// WithDocs shows resale certificate status and links to documents.
func (h *CustomersHandler) WithDocs(d *services.CustomerDocService) *CustomersHandler {
	h.Docs = d
	return h
}

func NewCustomersHandler(r *render.Renderer, svc *services.CustomerService) *CustomersHandler {
	return &CustomersHandler{Renderer: r, Service: svc}
}

func (h *CustomersHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	switch {
	case path == "/customers" && r.Method == http.MethodGet:
		h.list(w, r)
	case path == "/addcustomer" && r.Method == http.MethodGet:
		h.renderForm(w, r, http.StatusOK, nil, render.CustomerForm{Status: domain.CustomerActive}, nil)
	case path == "/addcustomer" && r.Method == http.MethodPost:
		h.save(w, r, nil)
	case path == "/customers" || path == "/addcustomer":
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	case strings.HasPrefix(path, "/customers/"):
		h.one(w, r)
	default:
		http.NotFound(w, r)
	}
}

// photo handles /customers/{id}/photo: GET serves the picture, POST
// uploads a new one and returns to the customer's edit page.
func (h *CustomersHandler) photo(w http.ResponseWriter, r *http.Request, saved domain.Customer) {
	if r.Method == http.MethodGet {
		data, at, err := h.Service.CustomerPhoto(r.Context(), saved.WorkspaceID, saved.ID)
		if errors.Is(err, services.ErrPhotoNotFound) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			log.Println("❌ customer photo error:", err)
			http.Error(w, "The photo could not be loaded.", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("Cache-Control", "private, max-age=3600")
		w.Header().Set("Last-Modified", at.UTC().Format(http.TimeFormat))
		w.Write(data)
		return
	}
	back := fmt.Sprintf("/customers/%d/edit", saved.ID)
	r.Body = http.MaxBytesReader(w, r.Body, 6<<20)
	if err := r.ParseMultipartForm(6 << 20); err != nil {
		http.Redirect(w, r, back+"?err=photo-large", http.StatusSeeOther)
		return
	}
	file, _, err := r.FormFile("image")
	if err != nil {
		http.Redirect(w, r, back+"?err=photo-missing", http.StatusSeeOther)
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, 5<<20+1))
	if err != nil {
		http.Redirect(w, r, back+"?err=photo-missing", http.StatusSeeOther)
		return
	}
	if err := h.Service.SetCustomerPhoto(r.Context(), saved.WorkspaceID, saved.ID, data); err != nil {
		var ie *services.ImageError
		if errors.As(err, &ie) {
			http.Redirect(w, r, back+"?err=photo-type", http.StatusSeeOther)
			return
		}
		log.Println("❌ save customer photo error:", err)
		http.Redirect(w, r, back+"?err=photo-failed", http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, back+"?photo=1", http.StatusSeeOther)
}

// one handles /customers/{id}/edit, /customers/{id}/delete and /customers/{id}/photo.
func (h *CustomersHandler) one(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/customers/")
	idPart, action, _ := strings.Cut(rest, "/")
	id, err := strconv.Atoi(idPart)
	if err != nil || id <= 0 || (action != "edit" && action != "delete" && action != "photo" && action != "statement") {
		http.NotFound(w, r)
		return
	}
	if action == "delete" && r.Method != http.MethodPost || r.Method != http.MethodGet && r.Method != http.MethodPost {
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
		return
	}
	if h.Service == nil {
		http.Error(w, "Customers are unavailable right now.", http.StatusServiceUnavailable)
		return
	}

	saved, err := h.Service.GetCustomer(r.Context(), workspaceID(r), id)
	if errors.Is(err, services.ErrCustomerNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		log.Println("❌ GetCustomer error:", err)
		http.Error(w, "The customer could not be loaded. Please try again.", http.StatusInternalServerError)
		return
	}

	switch {
	case action == "statement":
		h.statement(w, r, saved)
	case action == "photo":
		h.photo(w, r, saved)
	case action == "delete":
		h.delete(w, r, saved)
	case r.Method == http.MethodPost:
		h.save(w, r, &saved)
	default:
		var errs map[string]string
		switch r.URL.Query().Get("err") {
		case "orders":
			errs = map[string]string{"form": "This customer has orders, so they can't be deleted. Set their status to Inactive instead."}
		case "forbidden":
			errs = map[string]string{"form": "Only the workspace owner or an admin can delete customers."}
		case "photo-large":
			errs = map[string]string{"form": "Photos can be up to 5 MB. Choose a smaller one."}
		case "photo-missing":
			errs = map[string]string{"form": "Choose a photo to upload."}
		case "photo-type":
			errs = map[string]string{"form": "Choose a JPEG, PNG, GIF or WebP photo."}
		case "photo-failed":
			errs = map[string]string{"form": "The photo could not be saved. Please try again."}
		}
		h.renderForm(w, r, http.StatusOK, &saved, customerForm(saved), errs)
	}
}

func (h *CustomersHandler) list(w http.ResponseWriter, r *http.Request) {
	data := &render.RenderData{
		Title:       "Customers",
		Description: "People and companies you sell to",
		Page:        "customers",
	}
	view := &data.Customers
	ws := workspaceID(r)

	if h.Service == nil {
		view.Unavailable = true
	} else if customers, err := h.Service.ListCustomers(r.Context(), ws); err != nil {
		log.Println("❌ ListCustomers error:", err)
		view.Unavailable = true
	} else {
		activity, err := h.Service.CustomerActivity(r.Context(), ws)
		if err != nil {
			// The list is still useful without order totals.
			log.Println("❌ CustomerActivity error:", err)
		}
		canDocs := h.Docs != nil && canManage(r)
		var wholesale []int
		for _, c := range customers {
			if c.PriceLevel == domain.PriceLevelWholesale {
				wholesale = append(wholesale, c.ID)
			}
		}
		resale := map[int]string{}
		if canDocs && len(wholesale) > 0 {
			if resale, err = h.Docs.ResaleStatuses(r.Context(), ws, wholesale); err != nil {
				log.Println("❌ resale statuses:", err)
				resale = map[int]string{}
			}
		}
		for _, c := range customers {
			row := customerRow(c)
			addActivity(&row, activity[c.ID], businessCurrency(r))
			row.CanDocs = canDocs
			row.CanStatement = h.Statements != nil && canManage(r)
			row.Since = c.CreatedAt.In(businessLocation(r)).Format("Jan 2, 2006")
			if row.Wholesale = c.PriceLevel == domain.PriceLevelWholesale; row.Wholesale && canDocs {
				row.Resale = resale[c.ID]
				row.ResaleLabel = map[string]string{
					domain.ResaleOK: "Resale certificate on file", domain.ResaleExpiring: "Resale certificate expires soon",
					domain.ResaleUnverified: "Resale certificate to check", domain.ResaleExpired: "Resale certificate expired",
					domain.ResaleMissing: "No resale certificate",
				}[row.Resale]
			}
			view.Rows = append(view.Rows, row)
			if c.Status == domain.CustomerInactive {
				view.Inactive++
			} else {
				view.Active++
				if row.Unpaid > 0 {
					view.Owing++
				}
			}
		}
	}

	// ?customer=<id> selects a customer; ?added=<id> (older links) too.
	q := r.URL.Query()
	pick := q.Get("customer")
	if pick == "" {
		pick = q.Get("added")
	}
	if id, err := strconv.Atoi(pick); err == nil {
		for i, row := range view.Rows {
			if row.ID == id {
				view.SelectedID = id
				view.Rows[i].Selected = true
				switch {
				case q.Get("added") != "" || q.Get("msg") == "added":
					view.Notice = row.Name + " was added."
				case q.Get("msg") == "updated":
					view.Notice = row.Name + " was updated."
				}
			}
		}
	}
	if n := listNotice(r, services.ListCustomers); n != "" {
		view.Notice = n
	}
	if q.Get("msg") == "deleted" {
		view.Notice = "The customer was deleted."
	}
	view.CanImport = h.Service != nil && canManage(r)
	// No customer is opened unless asked for: on a phone the card is a
	// sheet over the list. Wide screens show the first one from script.

	if acct, ok := AccountFrom(r.Context()); ok {
		data.Account = accountBar(acct)
	}
	h.Renderer.OK(w, "customers", data)
}

// save creates a customer (saved is nil) or updates saved.
func (h *CustomersHandler) save(w http.ResponseWriter, r *http.Request, saved *domain.Customer) {
	if h.Service == nil {
		http.Error(w, "Customers are unavailable right now.", http.StatusServiceUnavailable)
		return
	}
	if err := r.ParseForm(); err != nil {
		h.renderForm(w, r, http.StatusBadRequest, saved, render.CustomerForm{}, map[string]string{"form": "Invalid form submission."})
		return
	}

	form := render.CustomerForm{
		FirstName:   r.PostFormValue("firstName"),
		LastName:    r.PostFormValue("lastName"),
		Company:     r.PostFormValue("company"),
		Email:       r.PostFormValue("email"),
		PhoneNumber: r.PostFormValue("phoneNumber"),
		Street:      r.PostFormValue("street"),
		City:        r.PostFormValue("city"),
		State:       r.PostFormValue("state"),
		ZipCode:     r.PostFormValue("zipCode"),
		Notes:       r.PostFormValue("notes"),
		Status:      r.PostFormValue("status"),
		PriceLevel:  r.PostFormValue("priceLevel"),
		Version:     r.PostFormValue("version"),
	}
	// Only owners and admins choose who pays wholesale prices.
	if !canPrice(r) {
		form.PriceLevel = domain.PriceLevelRetail
		if saved != nil {
			form.PriceLevel = saved.PriceLevel
		}
	}
	c := domain.Customer{
		PriceLevel:  form.PriceLevel,
		WorkspaceID: workspaceID(r),
		FirstName:   form.FirstName,
		LastName:    form.LastName,
		Company:     form.Company,
		Email:       form.Email,
		PhoneNumber: form.PhoneNumber,
		Street:      form.Street,
		City:        form.City,
		State:       form.State,
		ZipCode:     form.ZipCode,
		Notes:       form.Notes,
		Status:      form.Status,
	}

	var (
		out domain.Customer
		err error
		msg = "added"
	)
	if saved == nil {
		c.Status = domain.CustomerActive // new customers start active
		out, err = h.Service.CreateCustomer(r.Context(), c)
	} else {
		c.ID, c.WorkspaceID, msg = saved.ID, saved.WorkspaceID, "updated"
		c.OpenedVersion = openedVersion(form.Version)
		out, err = h.Service.UpdateCustomer(r.Context(), c)
	}

	var ce services.CustomerErrors
	switch {
	case errors.As(err, &ce):
		h.renderForm(w, r, http.StatusUnprocessableEntity, saved, form, ce)
		return
	case errors.Is(err, services.ErrCustomerNotFound):
		http.NotFound(w, r)
		return
	case errors.Is(err, services.ErrEditConflict):
		latest, err := h.Service.GetCustomer(r.Context(), saved.WorkspaceID, saved.ID)
		if err != nil {
			log.Println("❌ GetCustomer after a stale save:", err)
			h.renderForm(w, r, http.StatusConflict, saved, form, map[string]string{"form": "Someone else saved this customer while you were editing, so nothing was saved. Open the customer again and make your change."})
			return
		}
		typed := customerDifferences(services.NormalizedCustomer(r.Context(), c), latest, currency.LocalFor(config.BusinessCountry(r.Context())), canPrice(r))
		if len(typed) == 0 {
			out = latest // already saved, as after a double tap on Save
			break
		}
		shown := customerForm(latest)
		shown.Typed = typed
		h.renderForm(w, r, http.StatusConflict, &latest, shown, map[string]string{"form": fmt.Sprintf(staleSaveMsg, "customer")})
		return
	case err != nil:
		log.Printf("❌ Save customer (%s) error: %v", msg, err)
		h.renderForm(w, r, http.StatusInternalServerError, saved, form, map[string]string{"form": "The customer could not be saved. Please try again."})
		return
	}

	log.Printf("✅ Customer %s: id=%d", msg, out.ID)
	if saved == nil && r.URL.Query().Get("next") == "order" {
		http.Redirect(w, r, fmt.Sprintf("/addorder?customer=%d", out.ID), http.StatusSeeOther)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/customers?customer=%d&msg=%s", out.ID, msg), http.StatusSeeOther)
}

func (h *CustomersHandler) delete(w http.ResponseWriter, r *http.Request, saved domain.Customer) {
	editURL := fmt.Sprintf("/customers/%d/edit", saved.ID)
	if !canManage(r) {
		http.Redirect(w, r, editURL+"?err=forbidden", http.StatusSeeOther)
		return
	}
	err := h.Service.DeleteCustomer(r.Context(), saved.WorkspaceID, saved.ID)
	switch {
	case errors.Is(err, services.ErrCustomerHasOrders):
		http.Redirect(w, r, editURL+"?err=orders", http.StatusSeeOther)
	case errors.Is(err, services.ErrCustomerNotFound):
		http.NotFound(w, r)
	case err != nil:
		log.Println("❌ DeleteCustomer error:", err)
		http.Error(w, "The customer could not be deleted. Please try again.", http.StatusInternalServerError)
	default:
		log.Printf("✅ Customer deleted: id=%d", saved.ID)
		http.Redirect(w, r, "/customers?msg=deleted", http.StatusSeeOther)
	}
}

// staleSaveMsg tells someone their save was refused because the record
// changed after they opened it. The page then shows the latest version.
const staleSaveMsg = "Someone else saved this %s while you were editing it, so your change wasn't saved. Here is the latest version: make your change again."

// formVersion is a record's last save, for the form's hidden version field.
func formVersion(saved time.Time) string {
	if saved.IsZero() {
		return ""
	}
	return saved.UTC().Format(time.RFC3339Nano)
}

// openedVersion reads the version field. A form without a readable one,
// such as a page opened before the field existed, gives the zero time,
// which saves without the check.
func openedVersion(raw string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}
	}
	return t
}

// canManage reports whether the signed-in user is the workspace owner or
// an admin. Without accounts (no database) there is nobody to refuse.
func canManage(r *http.Request) bool {
	acct, ok := AccountFrom(r.Context())
	return !ok || acct.CanManageTeam()
}

// renderForm shows the add form (saved is nil) or the edit form for saved.
func (h *CustomersHandler) renderForm(w http.ResponseWriter, r *http.Request, status int, saved *domain.Customer, form render.CustomerForm, errs map[string]string) {
	form.CanSetLevel = canPrice(r)
	view := render.CustomersView{Form: form, Action: "/addcustomer"}
	view.Local = currency.LocalFor(config.BusinessCountry(r.Context()))
	view.States = view.Local.Regions
	// From "New customer" on the add order page: come back to the order.
	if saved == nil && r.URL.Query().Get("next") == "order" {
		view.Action = "/addcustomer?next=order"
	}
	data := &render.RenderData{
		Title:       "Add Customer",
		Description: "Add a person or company you sell to",
		Page:        "addcustomer",
	}
	if saved != nil {
		view.Editing, view.EditID = true, saved.ID
		view.Action = fmt.Sprintf("/customers/%d/edit", saved.ID)
		view.CanDelete = canManage(r)
		if h.Service != nil {
			if versions, err := h.Service.CustomerPhotoVersions(r.Context(), saved.WorkspaceID); err == nil {
				if at, ok := versions[saved.ID]; ok {
					view.PhotoURL = fmt.Sprintf("/customers/%d/photo?v=%d", saved.ID, at.UnixMilli())
				}
			}
			if activity, err := h.Service.CustomerActivity(r.Context(), saved.WorkspaceID); err == nil {
				view.HasOrders = activity[saved.ID].Orders > 0
			}
		}
		data.Title = "Edit Customer"
		data.Description = "Update " + services.CustomerName(*saved) + "'s details"
	}
	if len(errs) > 0 {
		copied := map[string]string{}
		for k, v := range errs {
			copied[k] = v
		}
		if copied["form"] == "" && status == http.StatusUnprocessableEntity {
			copied["form"] = "Please fix the highlighted fields."
		}
		errs = copied
	}
	data.Errors = errs
	data.Customers = view
	if acct, ok := AccountFrom(r.Context()); ok {
		data.Account = accountBar(acct)
	}
	h.Renderer.RenderStatus(w, status, "addcustomer", data)
}

// customerForm fills the edit form from a saved customer.
func customerForm(c domain.Customer) render.CustomerForm {
	return render.CustomerForm{
		FirstName: c.FirstName, LastName: c.LastName, Company: c.Company,
		Email: c.Email, PhoneNumber: c.PhoneNumber,
		Street: c.Street, City: c.City, State: c.State, ZipCode: c.ZipCode,
		Notes: c.Notes, Status: c.Status, PriceLevel: c.PriceLevel, Version: formVersion(c.UpdatedAt),
	}
}

func customerRow(c domain.Customer) render.CustomerRow {
	// "Austin, Texas 78701", leaving out any empty part.
	cityLine := strings.TrimSpace(strings.Join(strings.Fields(c.State+" "+c.ZipCode), " "))
	if c.City != "" && cityLine != "" {
		cityLine = c.City + ", " + cityLine
	} else if c.City != "" {
		cityLine = c.City
	}
	var address []string
	for _, line := range []string{c.Street, cityLine} {
		if line != "" {
			address = append(address, line)
		}
	}

	name := services.CustomerName(c)
	row := render.CustomerRow{
		ID:       c.ID,
		Name:     name,
		Initials: initials(name),
		Company:  c.Company,
		Email:    c.Email,
		Phone:    c.PhoneNumber,
		Address:  strings.Join(address, "\n"),
		Notes:    c.Notes,
		Status:   c.Status,
		Since:    c.CreatedAt.Format("Jan 2, 2006"),
	}
	if digits := phoneDigits(c.PhoneNumber); digits != "" {
		// html/template blocks tel: and sms: links unless marked safe;
		// these are built from digits and + only.
		row.PhoneURI, row.SMSURI = template.URL("tel:"+digits), template.URL("sms:"+digits)
	}
	return row
}

// addActivity copies a customer's order history into their row.
func addActivity(row *render.CustomerRow, a domain.CustomerActivity, money currency.Currency) {
	row.Orders, row.OpenOrders = a.Orders, a.OpenOrders
	row.Sales, row.Unpaid, row.UnpaidCount = a.Sales, a.Unpaid, a.UnpaidCount
	row.NextInvoiceID, row.NextInvoiceBalance = a.OldestUnpaidID, a.OldestUnpaidBalance
	if a.OldestUnpaidID != 0 {
		row.NextInvoiceCode = domain.Invoice{Number: a.OldestUnpaidNumber}.Code()
	}
	if a.LastOrderOn != nil {
		row.LastOrder = a.LastOrderOn.Format("Jan 2, 2006")
	}
	for _, o := range a.RecentOrders {
		or := render.CustomerOrderRow{
			ID:          o.ID,
			Code:        domain.Order{Number: o.Number}.Code(),
			Date:        o.OrderDate.Format("Jan 2, 2006"),
			Status:      o.Status,
			StatusLabel: orderStatusLabel(o.Status),
			Total:       o.Total,
		}
		if o.InvoiceID != 0 {
			or.InvoiceID = o.InvoiceID
			or.InvoiceCode = domain.Invoice{Number: o.InvoiceNumber}.Code()
			or.InvoiceStatus = o.InvoiceStatus
			if o.InvoiceStatus == domain.InvoiceStatusUnpaid && o.InvoicePaid > 0 {
				or.InvoicePaid, or.InvoiceDue = o.InvoicePaid, o.InvoiceDue
			}
		}
		or.Returned, or.Voided = o.Returned, o.Voided
		row.Recent = append(row.Recent, or)
	}
	for _, l := range a.RecentMoney {
		row.Money = append(row.Money, render.CustomerMoneyRow{
			Date:   l.Date.Format("Jan 2, 2006"),
			Label:  statementDescription(l),
			Amount: money.Cents(abs64(l.Cents)),
			In:     l.Kind == domain.StatementPayment,
		})
	}
}
