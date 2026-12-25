package handlers

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/mail"
	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

// CustomerDocsHandler serves a customer's documents (resale certificates,
// licenses, W-9s and the like) for owners and admins, and the upload page
// a customer opens from a request link.
type CustomerDocsHandler struct {
	Renderer  *render.Renderer
	Docs      *services.CustomerDocService
	Customers *services.CustomerService
	Mailer    mail.Mailer
	BaseURL   string
	Location  *time.Location
}

func NewCustomerDocsHandler(r *render.Renderer, docs *services.CustomerDocService, customers *services.CustomerService, m mail.Mailer, baseURL string, loc *time.Location) *CustomerDocsHandler {
	if loc == nil {
		loc = time.UTC
	}
	return &CustomerDocsHandler{Renderer: r, Docs: docs, Customers: customers, Mailer: m, BaseURL: strings.TrimRight(baseURL, "/"), Location: loc}
}

var customerDocNotices = map[string]string{
	"added":     "Document added.",
	"verified":  "Marked as verified.",
	"unverify":  "Marked as not verified.",
	"deleted":   "Document deleted.",
	"emailed":   "Request emailed. The link works for 14 days.",
	"cancelled": "Link cancelled. It no longer works.",
}

var customerDocErrors = map[string]string{
	"missing": "That document or link was not found.",
	"failed":  "That didn't work. Please try again.",
	"email":   "The email could not be sent. Copy the link instead.",
}

const docUploadLimit = services.MaxCustomerDocBytes + 64<<10

func (h *CustomerDocsHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h.Docs == nil || h.Customers == nil {
		http.Error(w, "Documents are unavailable right now.", http.StatusServiceUnavailable)
		return
	}
	switch r.Pattern {
	case "GET /docs/{token}", "POST /docs/{token}":
		h.upload(w, r)
		return
	}
	if acct, ok := AccountFrom(r.Context()); ok && !acct.CanManageTeam() {
		http.Error(w, "Only owners and admins can see customer documents.", http.StatusForbidden)
		return
	}
	cid, _ := strconv.Atoi(r.PathValue("id"))
	customer, err := h.Customers.GetCustomer(r.Context(), workspaceID(r), cid)
	if errors.Is(err, services.ErrCustomerNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		log.Println("❌ customer documents: customer:", err)
		http.Error(w, "Something went wrong. Please try again.", http.StatusInternalServerError)
		return
	}
	base := fmt.Sprintf("/customers/%d/documents", customer.ID)
	docID, _ := strconv.Atoi(r.PathValue("doc"))
	switch r.Pattern {
	case "GET /customers/{id}/documents":
		h.page(w, r, customer, http.StatusOK, nil)
	case "POST /customers/{id}/documents":
		h.add(w, r, customer)
	case "GET /customers/{id}/documents/{doc}":
		h.file(w, r, customer.ID, docID)
	case "POST /customers/{id}/documents/{doc}/verify":
		acct, _ := AccountFrom(r.Context())
		on := r.FormValue("verified") != "0"
		err := h.Docs.SetVerified(r.Context(), customer.WorkspaceID, customer.ID, docID, acct.User.ID, on)
		h.after(w, r, base, err, map[bool]string{true: "verified", false: "unverify"}[on])
	case "POST /customers/{id}/documents/{doc}/delete":
		h.after(w, r, base, h.Docs.Delete(r.Context(), customer.WorkspaceID, customer.ID, docID), "deleted")
	case "POST /customers/{id}/documents/request":
		h.request(w, r, customer)
	case "POST /customers/{id}/documents/requests/{doc}/cancel":
		h.after(w, r, base, h.Docs.CancelRequest(r.Context(), customer.WorkspaceID, customer.ID, docID), "cancelled")
	default:
		http.NotFound(w, r)
	}
}

func (h *CustomerDocsHandler) after(w http.ResponseWriter, r *http.Request, base string, err error, msg string) {
	switch {
	case err == nil:
		http.Redirect(w, r, base+"?msg="+msg, http.StatusSeeOther)
	case errors.Is(err, services.ErrCustomerDocNotFound), errors.Is(err, services.ErrDocRequestNotFound):
		http.Redirect(w, r, base+"?err=missing", http.StatusSeeOther)
	default:
		log.Println("❌ customer documents:", err)
		http.Redirect(w, r, base+"?err=failed", http.StatusSeeOther)
	}
}

func (h *CustomerDocsHandler) loc(ctx context.Context) *time.Location {
	return config.BusinessLocation(ctx, h.Location)
}

func docKinds() []render.Option {
	out := make([]render.Option, 0, len(domain.CustomerDocKinds))
	for _, k := range domain.CustomerDocKinds {
		out = append(out, render.Option{Value: k, Label: domain.CustomerDocLabel(k)})
	}
	return out
}

func humanSize(n int) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%d KB", n/(1<<10))
	}
	return fmt.Sprintf("%d bytes", n)
}

func resaleBanner(status string, docs []domain.CustomerDocument, today time.Time) (string, string) {
	var best *domain.CustomerDocument
	for i := range docs {
		d := &docs[i]
		if d.Kind == domain.DocResaleCertificate && !d.Expired(today) && (best == nil || (d.VerifiedAt != nil && best.VerifiedAt == nil)) {
			best = d
		}
	}
	detail := ""
	if best != nil {
		var parts []string
		if best.IssuingState != "" {
			parts = append(parts, best.IssuingState)
		}
		if best.Number != "" {
			parts = append(parts, "#"+best.Number)
		}
		if best.ExpiresOn != nil {
			parts = append(parts, "expires "+best.ExpiresOn.Format("Jan 2, 2006"))
		} else {
			parts = append(parts, "no expiration date")
		}
		detail = strings.Join(parts, " · ")
	}
	switch status {
	case domain.ResaleOK:
		return "Resale certificate on file", detail
	case domain.ResaleExpiring:
		return "Resale certificate expires soon", detail + ". Ask for a new one before it runs out."
	case domain.ResaleUnverified:
		return "Resale certificate needs checking", "Open it, check the name, number and date, then mark it verified."
	case domain.ResaleExpired:
		return "Resale certificate expired", "Ask for a current one before selling tax-free."
	}
	return "No resale certificate on file", "Wholesale buyers who skip sales tax should give you one. Upload it or ask them for it."
}

func (h *CustomerDocsHandler) page(w http.ResponseWriter, r *http.Request, c domain.Customer, status int, view *render.CustomerDocsView) {
	if view == nil {
		view = &render.CustomerDocsView{}
	}
	q := r.URL.Query()
	if view.Notice == "" {
		view.Notice = customerDocNotices[q.Get("msg")]
	}
	if view.Error == "" {
		view.Error = customerDocErrors[q.Get("err")]
	}
	view.CustomerID, view.CustomerName = c.ID, services.CustomerName(c)
	view.Wholesale = c.PriceLevel == domain.PriceLevelWholesale
	view.Kinds, view.States = docKinds(), services.USStates
	view.CustomerEmail = c.Email
	view.CanEmail = c.Email != "" && h.Mailer != nil
	loc := h.loc(r.Context())
	today := time.Now().In(loc)
	docs, err := h.Docs.List(r.Context(), c.WorkspaceID, c.ID)
	if err != nil {
		log.Println("❌ customer documents: list:", err)
		view.Error = customerDocErrors["failed"]
	}
	view.Resale = domain.ResaleStatus(docs, today)
	view.ResaleTitle, view.ResaleDetail = resaleBanner(view.Resale, docs, today)
	for _, d := range docs {
		row := render.CustomerDocRow{
			ID: d.ID, Kind: d.Kind, KindLabel: domain.CustomerDocLabel(d.Kind), Title: d.Title,
			Number: d.Number, State: d.IssuingState, FileName: d.FileName, Size: humanSize(d.Size),
			Added: d.CreatedAt.In(loc).Format("Jan 2, 2006"), FromCustomer: d.Source == "customer",
			Verified: d.VerifiedAt != nil, FileType: "PDF",
		}
		if strings.HasPrefix(d.ContentType, "image/") {
			row.FileType = "Photo"
		}
		if d.ExpiresOn != nil {
			row.Expires = d.ExpiresOn.Format("Jan 2, 2006")
			switch {
			case d.Expired(today):
				row.ExpiryState = "expired"
			case d.ExpiresWithin(today, 30):
				row.ExpiryState = "expiring"
			}
		}
		view.Docs = append(view.Docs, row)
	}
	requested := map[string]bool{}
	if reqs, err := h.Docs.Requests(r.Context(), c.WorkspaceID, c.ID); err == nil {
		for _, rq := range reqs {
			var labels []string
			for _, k := range rq.Kinds {
				labels = append(labels, domain.CustomerDocLabel(k))
				requested[k] = true
			}
			row := render.CustomerDocRequestRow{ID: rq.ID, Kinds: strings.Join(labels, ", "),
				Sent: rq.CreatedAt.In(loc).Format("Jan 2"), Expires: rq.ExpiresAt.In(loc).Format("Jan 2")}
			if rq.LastUploadAt != nil {
				row.LastUp = rq.LastUploadAt.In(loc).Format("Jan 2, 3:04 PM")
			}
			view.Requests = append(view.Requests, row)
		}
	} else {
		log.Println("❌ customer documents: requests:", err)
	}
	for _, s := range domain.KindStatuses(docs, requested, today) {
		view.Checklist = append(view.Checklist, render.CustomerDocStatusRow{
			Label: domain.CustomerDocLabel(s.Kind), Status: s.Status,
			StatusLabel: kindStatusLabel(s.Status), Action: domain.NextAction(s.Status),
		})
	}
	w.Header().Set("Cache-Control", "private, no-store")
	h.Renderer.RenderStatus(w, status, "customer_documents", &render.RenderData{
		Title: "Documents · " + view.CustomerName, Page: "customer_documents",
		Account: accountFor(r), CustomerDocs: view,
	})
}

// readDocForm reads a document upload form (business or customer side).
func readDocForm(w http.ResponseWriter, r *http.Request) (services.CustomerDocInput, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, docUploadLimit)
	in := services.CustomerDocInput{}
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		return in, false
	}
	in.Kind, in.Title, in.Number = r.PostFormValue("kind"), r.PostFormValue("title"), r.PostFormValue("number")
	in.State, in.ExpiresOn = r.PostFormValue("state"), r.PostFormValue("expires")
	if f, fh, err := r.FormFile("file"); err == nil {
		data, err := io.ReadAll(io.LimitReader(f, services.MaxCustomerDocBytes+1))
		f.Close()
		if err != nil {
			return in, false
		}
		in.Data, in.FileName = data, fh.Filename
	}
	return in, true
}

func (h *CustomerDocsHandler) add(w http.ResponseWriter, r *http.Request, c domain.Customer) {
	in, ok := readDocForm(w, r)
	if !ok {
		h.page(w, r, c, http.StatusRequestEntityTooLarge, &render.CustomerDocsView{
			Error: "That file is over 10 MB. Try a smaller PDF or photo."})
		return
	}
	in.WorkspaceID, in.CustomerID = c.WorkspaceID, c.ID
	acct, _ := AccountFrom(r.Context())
	_, err := h.Docs.Add(r.Context(), in, acct.User.ID)
	var fe services.TaskErrors
	switch {
	case err == nil:
		http.Redirect(w, r, fmt.Sprintf("/customers/%d/documents?msg=added", c.ID), http.StatusSeeOther)
	case errors.As(err, &fe):
		h.page(w, r, c, http.StatusUnprocessableEntity, &render.CustomerDocsView{Errors: fe, Error: "Please fix the highlighted fields."})
	default:
		log.Println("❌ add customer document:", err)
		h.page(w, r, c, http.StatusInternalServerError, &render.CustomerDocsView{Error: customerDocErrors["failed"]})
	}
}

func (h *CustomerDocsHandler) file(w http.ResponseWriter, r *http.Request, customerID, id int) {
	d, data, err := h.Docs.File(r.Context(), workspaceID(r), customerID, id)
	if errors.Is(err, services.ErrCustomerDocNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		log.Println("❌ customer document file:", err)
		http.Error(w, "Something went wrong. Please try again.", http.StatusInternalServerError)
		return
	}
	name := d.FileName
	if name == "" {
		name = strings.ReplaceAll(strings.ToLower(domain.CustomerDocLabel(d.Kind)), " ", "-")
	}
	disposition := "inline"
	if r.URL.Query().Get("download") == "1" {
		disposition = "attachment"
	}
	h2 := w.Header()
	h2.Set("Content-Type", d.ContentType)
	h2.Set("Content-Disposition", mime.FormatMediaType(disposition, map[string]string{"filename": name}))
	h2.Set("X-Content-Type-Options", "nosniff")
	h2.Set("Cache-Control", "private, no-store")
	h2.Set("Content-Length", strconv.Itoa(len(data)))
	_, _ = w.Write(data)
}

func (h *CustomerDocsHandler) request(w http.ResponseWriter, r *http.Request, c domain.Customer) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form submission.", http.StatusBadRequest)
		return
	}
	acct, _ := AccountFrom(r.Context())
	token, err := h.Docs.Request(r.Context(), c.WorkspaceID, c.ID, acct.User.ID, r.PostForm["kinds"], r.PostForm.Get("message"))
	var fe services.TaskErrors
	switch {
	case errors.As(err, &fe):
		h.page(w, r, c, http.StatusUnprocessableEntity, &render.CustomerDocsView{Errors: fe, Error: "Please fix the highlighted fields."})
		return
	case err != nil:
		log.Println("❌ request customer documents:", err)
		h.page(w, r, c, http.StatusInternalServerError, &render.CustomerDocsView{Error: customerDocErrors["failed"]})
		return
	}
	link := h.BaseURL + "/docs/" + token
	if r.PostForm.Get("send") == "email" && c.Email != "" && h.Mailer != nil {
		business := ""
		if acct.Workspace != nil {
			business = acct.Workspace.Name
		}
		var asked []string
		for _, k := range r.PostForm["kinds"] {
			if l := domain.CustomerDocLabel(k); l != "" {
				asked = append(asked, "- "+l)
			}
		}
		body := fmt.Sprintf("Hi %s,\n\n%s asks you to upload these documents for your account:\n\n%s\n\n", services.CustomerName(c), business, strings.Join(asked, "\n"))
		if note := strings.TrimSpace(r.PostForm.Get("message")); note != "" {
			body += note + "\n\n"
		}
		body += "Upload them here (no account needed; the link works for 14 days):\n" + link + "\n\nYou can take a photo with your phone or upload a PDF.\n"
		err := h.Mailer.Send(r.Context(), mail.Message{To: c.Email, Subject: business + " needs a few documents from you",
			Body: body, FromName: business + " via AumKeeper", ReplyTo: acct.User.Email})
		if err == nil {
			http.Redirect(w, r, fmt.Sprintf("/customers/%d/documents?msg=emailed", c.ID), http.StatusSeeOther)
			return
		}
		log.Println("❌ email document request:", err)
		h.page(w, r, c, http.StatusOK, &render.CustomerDocsView{NewLink: link, Error: customerDocErrors["email"]})
		return
	}
	h.page(w, r, c, http.StatusOK, &render.CustomerDocsView{NewLink: link, Notice: "Link created. Send it to your customer; it works for 14 days."})
}

// upload is the customer's page from a request link: no account, just the
// documents asked for.
func (h *CustomerDocsHandler) upload(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Referrer-Policy", "strict-origin")
	w.Header().Set("X-Robots-Tag", "noindex")
	w.Header().Set("Cache-Control", "no-store")
	token := r.PathValue("token")
	q, business, customer, err := h.Docs.OpenRequest(r.Context(), token)
	view := &render.CustomerDocsView{Token: token, Business: business, CustomerName: customer, States: services.USStates}
	if errors.Is(err, services.ErrDocRequestNotFound) {
		view.Error = "This link has expired or was cancelled. Ask " + orElse(business, "the business") + " for a new one."
		h.Renderer.RenderStatus(w, http.StatusNotFound, "customer_doc_upload", &render.RenderData{Title: "Upload documents", CustomerDocs: view})
		return
	}
	if err != nil {
		log.Println("❌ document request link:", err)
		serviceUnavailable(w, r)
		return
	}
	status := http.StatusOK
	if r.Method == http.MethodPost {
		in, ok := readDocForm(w, r)
		var fe services.TaskErrors
		switch {
		case !ok:
			view.Error, status = "That file is over 10 MB. Try a smaller PDF or photo.", http.StatusRequestEntityTooLarge
		default:
			err := h.Docs.AddFromRequest(r.Context(), q, in)
			switch {
			case err == nil:
				http.Redirect(w, r, "/docs/"+token+"?sent="+in.Kind, http.StatusSeeOther)
				return
			case errors.As(err, &fe):
				view.Errors, view.Error, status = fe, "Please fix the highlighted fields.", http.StatusUnprocessableEntity
			case errors.Is(err, services.ErrDocRequestNotFound):
				view.Error, status = "This link has expired or was cancelled.", http.StatusNotFound
			default:
				log.Println("❌ customer document upload:", err)
				view.Error, status = "That didn't work. Please try again.", http.StatusInternalServerError
			}
		}
	}
	if sent := domain.CustomerDocLabel(r.URL.Query().Get("sent")); sent != "" && view.Error == "" {
		// "resale certificate", but keep "W-9" and "EIN" as they are.
		if strings.ToUpper(sent) != sent && !strings.ContainsAny(sent[1:2], "ABCDEFGHIJKLMNOPQRSTUVWXYZ-") {
			sent = strings.ToLower(sent[:1]) + sent[1:]
		}
		view.Notice = "Thanks! We received your " + sent + "."
		view.Next = orElse(business, "The business") + " will review it and contact you if anything else is needed. You don't need to do anything more for this document."
	}
	received := map[string]int{}
	if docs, err := h.Docs.List(r.Context(), q.WorkspaceID, q.CustomerID); err == nil {
		for _, d := range docs {
			if d.Source == "customer" && !d.CreatedAt.Before(q.CreatedAt) {
				received[d.Kind]++
			}
		}
	}
	done := true
	for _, k := range q.Kinds {
		view.Asked = append(view.Asked, render.CustomerDocAsk{Kind: k, Label: domain.CustomerDocLabel(k),
			IsResale: k == domain.DocResaleCertificate, Received: received[k]})
		done = done && received[k] > 0
	}
	view.Done, view.Message = done, q.Message
	view.ExpiresOn = q.ExpiresAt.In(h.Location).Format("January 2")
	h.Renderer.RenderStatus(w, status, "customer_doc_upload", &render.RenderData{Title: "Upload documents for " + business, CustomerDocs: view})
}

func orElse(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// kindStatusLabel names a document kind's status for the checklist.
func kindStatusLabel(status string) string {
	switch status {
	case domain.KindVerified:
		return "Verified"
	case domain.KindReceived:
		return "Received, not checked"
	case domain.KindRequested:
		return "Requested"
	case domain.KindExpired:
		return "Expired"
	}
	return "Missing"
}
