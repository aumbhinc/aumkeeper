package handlers

import (
	"encoding/hex"
	"errors"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// CleanSlateHandler is AumKeeper staff's page for Operation Clean Slate
// (#1048, #1116). Only platform admins (ADMIN_EMAILS) get in; everyone else,
// owners included, gets 404.
//
//	GET  /admin/clean-slate               read-only inventory of every business, counts only
//	GET  /admin/clean-slate/preview?ws=N  dry run for one business: what goes, what stays, every blocker
//	POST /admin/clean-slate/remove        remove one business the founder approved
//
// Removal is off unless the founder's approved list is set
// (CLEAN_SLATE_APPROVED_IDS). Even then a business is removed only when it
// is on that list with the review code of its present state, is not
// protected (Picayune G Mart, CLEAN_SLATE_PROTECTED_IDS), has no money
// records or own domain, has not been sent the pricing notice, and the admin
// types its name and REMOVE. The store checks all of it again inside the
// removing transaction. Every preview, refusal and removal is audited.
//
// Mount it like the other staff pages (RequireWorkspaceOrPlatformAdmin).
type CleanSlateHandler struct {
	Renderer *render.Renderer
	Store    *repository.CleanSlateStore
	IsAdmin  func(email string) bool
	Policy   repository.RemovalPolicy
	Loc      *time.Location
}

func NewCleanSlateHandler(r *render.Renderer, store *repository.CleanSlateStore, isAdmin func(string) bool, policy repository.RemovalPolicy) *CleanSlateHandler {
	return &CleanSlateHandler{Renderer: r, Store: store, IsAdmin: isAdmin, Policy: policy, Loc: time.UTC}
}

const cleanSlatePath = "/admin/clean-slate"

// ParseIDList reads a comma-separated list of business ids, as set in
// CLEAN_SLATE_APPROVED_IDS and CLEAN_SLATE_PROTECTED_IDS. Anything that is
// not a positive whole number is reported and left out.
func ParseIDList(s string) (map[int]bool, []string) {
	ids := map[int]bool{}
	var bad []string
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		n, err := strconv.Atoi(part)
		if err != nil || n <= 0 {
			bad = append(bad, part)
			continue
		}
		ids[n] = true
	}
	return ids, bad
}

// ParseApprovals reads CLEAN_SLATE_APPROVED_IDS: comma-separated id:code,
// the code being the one the dry run showed. An id without a code, a code of
// the wrong shape or an id listed twice is reported and left out.
func ParseApprovals(s string) (map[int]string, []string) {
	approved := map[int]string{}
	var bad []string
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		id, code, _ := strings.Cut(part, ":")
		n, err := strconv.Atoi(id)
		_, hexErr := hex.DecodeString(code)
		if _, twice := approved[n]; err != nil || n <= 0 || twice || hexErr != nil || len(code) != repository.ReviewCodeLength {
			bad = append(bad, part)
			continue
		}
		approved[n] = strings.ToLower(code)
	}
	return approved, bad
}

func (h *CleanSlateHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	acct, ok := AccountFrom(r.Context())
	if h.IsAdmin == nil || !ok || !h.IsAdmin(acct.User.Email) {
		http.NotFound(w, r)
		return
	}
	if h.Store == nil {
		http.Error(w, "Unavailable", http.StatusServiceUnavailable)
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == cleanSlatePath:
		h.inventory(w, r, acct)
	case r.Method == http.MethodGet && r.URL.Path == cleanSlatePath+"/preview":
		h.preview(w, r, acct)
	case r.Method == http.MethodPost && r.URL.Path == cleanSlatePath+"/remove":
		h.remove(w, r, acct)
	default:
		http.NotFound(w, r)
	}
}

var cleanSlateErrors = map[string]string{
	"confirm": "Nothing was removed. Type REMOVE in the box to confirm.",
	"name":    "Nothing was removed. The name you typed does not match the business.",
	"blocked": "Nothing was removed. The business can't be removed; the reasons are listed below.",
	"off":     "Nothing was removed. Removal is off until the founder's approved list is set.",
	"nobiz":   "That business was not found.",
	"failed":  "Something went wrong. Nothing was removed.",
}

func (h *CleanSlateHandler) loc() *time.Location {
	if h.Loc != nil {
		return h.Loc
	}
	return time.UTC
}

func (h *CleanSlateHandler) row(b repository.CleanSlateBusiness) render.CleanSlateRow {
	plan := b.SubscriptionStatus
	if plan == "" {
		plan = "none"
	}
	_, approved := h.Policy.Approved[b.ID]
	tables := make([]render.CleanSlateTable, 0, len(b.Tables))
	for name, n := range b.Tables {
		tables = append(tables, render.CleanSlateTable{Name: name, Rows: n})
	}
	sort.Slice(tables, func(i, j int) bool { return tables[i].Name < tables[j].Name })
	return render.CleanSlateRow{
		ServiceInquiries: b.ServiceInquiries, CustomDomains: b.CustomDomains,
		ReviewCode: b.ReviewCode, Tables: tables,
		ID: b.ID, Name: b.Name, Created: b.CreatedAt.In(h.loc()).Format("Jan 2, 2006"),
		Class: h.Policy.Class(b), Unclaimed: b.Unclaimed,
		Members: b.Members, StoreStaff: b.StoreStaff, Locations: b.Locations, Products: b.Products,
		Customers: b.Customers, Orders: b.Orders, OnlineOrders: b.OnlineOrders,
		Invoices: b.Invoices, InvoicePayments: b.InvoicePayments, InvoicePaymentsTotal: b.InvoicePaymentsTotal,
		PlanOrders: b.PlanOrders, PlanOrdersActivated: b.PlanOrdersActivated, Plan: plan,
		CardSubscription: b.CardSubscription, Journals: b.Journals, JournalsPosted: b.JournalsPosted,
		PayrollRuns: b.PayrollRuns, PayrollRunsPaid: b.PayrollRunsPaid, TimeEntries: b.TimeEntries,
		Storefront: b.Storefront, StorefrontPublished: b.StorefrontPublished,
		Approved: approved, PricingNoticeSent: b.PricingNoticeSent,
		Blockers: h.Policy.Blockers(b),
	}
}

func (h *CleanSlateHandler) view(q url.Values) render.CleanSlateView {
	return render.CleanSlateView{
		RemovalEnabled: h.Policy.Enabled(),
		ApprovedCount:  len(h.Policy.Approved),
		Error:          cleanSlateErrors[q.Get("err")],
	}
}

func (h *CleanSlateHandler) render(w http.ResponseWriter, acct domain.Account, v render.CleanSlateView) {
	data := &render.RenderData{Title: "Clean slate", Page: "clean_slate", Account: accountBar(acct), CleanSlate: v}
	data.Auth.UserEmail = acct.User.Email
	h.Renderer.OK(w, "clean_slate", data)
}

func (h *CleanSlateHandler) inventory(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	v := h.view(r.URL.Query())
	businesses, totals, err := h.Store.Inventory(r.Context())
	if err != nil {
		log.Println("❌ clean slate inventory:", err)
		v.Error = "The inventory can't be loaded right now."
	}
	// The address only says which business to look up; the audit says
	// whether this admin really removed it.
	if id, _ := strconv.Atoi(r.URL.Query().Get("removed")); id > 0 {
		name, removed, err := h.Store.RemovedBy(r.Context(), id, acct.User.ID)
		if err != nil {
			log.Println("❌ clean slate removal record:", err)
		}
		if removed {
			v.Notice = "Removed " + name + ". Run the checks in docs/clean-slate.md, Step 3, and record them on #1048."
		}
	}
	v.Users, v.Businesses, v.ExtraLocations = totals.Users, totals.Businesses, totals.ExtraLocations
	v.Storefronts, v.StorefrontsPublished = totals.Storefronts, totals.StorefrontsPublished
	for _, b := range businesses {
		if _, ok := h.Policy.Approved[b.ID]; ok {
			// Its blockers depend on its review code.
			full, err := h.Store.Business(r.Context(), b.ID)
			if err != nil {
				log.Println("❌ clean slate inventory:", err)
				v.Error = "The inventory can't be loaded completely right now."
			} else {
				b = full
			}
		}
		v.Rows = append(v.Rows, h.row(b))
	}
	h.render(w, acct, v)
}

func (h *CleanSlateHandler) preview(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	q := r.URL.Query()
	id, _ := strconv.Atoi(strings.TrimSpace(q.Get("ws")))
	if id <= 0 {
		http.NotFound(w, r)
		return
	}
	b, err := h.Store.Business(r.Context(), id)
	if errors.Is(err, repository.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		log.Println("❌ clean slate preview:", err)
		http.Error(w, "The business can't be loaded right now.", http.StatusInternalServerError)
		return
	}
	row := h.row(b)
	if err := h.Store.RecordPreview(r.Context(), b, row.Blockers, acct.User.ID, acct.User.Email); err != nil {
		// The dry run is not shown unless it is on the record.
		log.Println("❌ clean slate preview audit:", err)
		http.Error(w, "The preview can't be recorded right now.", http.StatusInternalServerError)
		return
	}
	v := h.view(q)
	v.Preview = &row
	h.render(w, acct, v)
}

func (h *CleanSlateHandler) previewURL(id int, code string) string {
	q := url.Values{"ws": {strconv.Itoa(id)}}
	if code != "" {
		q.Set("err", code)
	}
	return cleanSlatePath + "/preview?" + q.Encode()
}

func (h *CleanSlateHandler) remove(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}
	id, _ := strconv.Atoi(strings.TrimSpace(r.PostForm.Get("ws")))
	if id <= 0 {
		http.Redirect(w, r, cleanSlatePath+"?err=nobiz", http.StatusSeeOther)
		return
	}
	// The store makes every check, so every refusal is audited.
	b, err := h.Store.Remove(r.Context(), id, h.Policy, r.PostForm.Get("name"), r.PostForm.Get("confirm"), acct.User.ID, acct.User.Email)
	var blocked *repository.RemovalBlockedError
	switch {
	case err == nil:
		log.Printf("🧹 clean slate: business %d removed by platform admin %d", b.ID, acct.User.ID)
		// The id only: a business name does not belong in an address.
		http.Redirect(w, r, cleanSlatePath+"?removed="+strconv.Itoa(b.ID), http.StatusSeeOther)
	case errors.Is(err, repository.ErrNotFound):
		http.Redirect(w, r, cleanSlatePath+"?err=nobiz", http.StatusSeeOther)
	case errors.Is(err, repository.ErrRemovalDisabled):
		http.Redirect(w, r, h.previewURL(id, "off"), http.StatusSeeOther)
	case errors.Is(err, repository.ErrRemovalNotConfirmed):
		http.Redirect(w, r, h.previewURL(id, "confirm"), http.StatusSeeOther)
	case errors.Is(err, repository.ErrRemovalNameMismatch):
		http.Redirect(w, r, h.previewURL(id, "name"), http.StatusSeeOther)
	case errors.As(err, &blocked):
		http.Redirect(w, r, h.previewURL(id, "blocked"), http.StatusSeeOther)
	default:
		log.Println("❌ clean slate remove:", err)
		http.Redirect(w, r, h.previewURL(id, "failed"), http.StatusSeeOther)
	}
}
