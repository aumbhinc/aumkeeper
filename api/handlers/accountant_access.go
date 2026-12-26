package handlers

import (
	"net/http"
	"regexp"

	"aumkeeper/internal/domain"
)

// AccountantHome is where an accountant starts: the reports.
const AccountantHome = "/executive"

// accountantRoutes are the only requests an accountant may make inside a
// business (#1537). requireWorkspace refuses everything else before a handler
// runs, so a route added later is closed to accountants until it is listed
// here. The handlers behind these still check what they always did.
//
// Left out on purpose: payroll, staff and the timesheet (what people earn),
// customers and products, the full data export (it holds staff and customer
// records), Team, Billing, the online store, Aum and feedback.
var accountantRoutes = []struct {
	method string
	path   *regexp.Regexp
	// finance routes also need an owner to have allowed this accountant to
	// change the financial settings.
	finance bool
}{
	{method: http.MethodGet, path: regexp.MustCompile(`^/executive(/export\.csv|/tax)?$`)},
	{method: http.MethodGet, path: regexp.MustCompile(`^/ledger$`)}, // and its CSV
	{method: http.MethodGet, path: regexp.MustCompile(`^/cash-(drawer|opening)$`)},
	{method: http.MethodGet, path: regexp.MustCompile(`^/orders(/\d+/receipt)?$`)},
	{method: http.MethodGet, path: regexp.MustCompile(`^/invoices(/\d+\.pdf)?$`)},
	{method: http.MethodGet, path: regexp.MustCompile(`^/purchasing(/orders/\d+|/suppliers(/\d+)?)?$`)},
	{method: http.MethodGet, path: regexp.MustCompile(`^/purchasing/payables(\.csv)?$`)},
	{method: http.MethodGet, path: regexp.MustCompile(`^/purchasing/suppliers/\d+/statement$`)},
	{method: http.MethodGet, path: regexp.MustCompile(`^/settings/business(/summary(\.csv)?|/tax-categories)?$`)},
	{method: http.MethodPost, path: regexp.MustCompile(`^/settings/business/preview$`)}, // works out an example, saves nothing
	{method: http.MethodPost, path: regexp.MustCompile(`^/settings/business(/tax-categories)?$`), finance: true},
	// Their own sign-in. Requiring two-factor of others stays the owner's.
	{method: http.MethodGet, path: regexp.MustCompile(`^/account/two-factor$`)},
	{method: http.MethodPost, path: regexp.MustCompile(`^/account/two-factor/(setup|confirm|recovery-codes|disable)$`)},
}

// roleMayOpen reports whether the person's role lets this request reach its
// handler at all. Owners, admins and members are left to the handlers, as
// before. A role this release doesn't know, such as one a later release
// added, gets nothing: read as a member it would be able to sell.
func roleMayOpen(r *http.Request, acct domain.Account) bool {
	if acct.Workspace == nil {
		return true // no business, so no role in one
	}
	switch acct.Role {
	case domain.RoleOwner, domain.RoleAdmin, domain.RoleMember:
		return true
	case domain.RoleAccountant:
	default:
		return false
	}
	method := r.Method
	if method == http.MethodHead {
		method = http.MethodGet
	}
	for _, route := range accountantRoutes {
		if route.method == method && route.path.MatchString(r.URL.Path) {
			return !route.finance || acct.CanChangeFinance()
		}
	}
	return false
}

// mayUseBooks reports whether acct may make this request of the ledger, the
// cash drawer or purchasing: reading for everyone who sees the books,
// anything else for owners and admins.
func mayUseBooks(r *http.Request, acct domain.Account) bool {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return acct.CanSeeBooks()
	}
	return acct.CanManageTeam()
}

// refuseRole answers a request roleMayOpen refused. The dashboard, where
// sign-in and every page's way back lead, becomes the accountant's reports.
func refuseRole(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	w.Header().Set("Cache-Control", "private, no-store")
	reading := r.Method == http.MethodGet || r.Method == http.MethodHead
	if reading && r.URL.Path == "/dashboard" && acct.IsAccountant() {
		http.Redirect(w, r, AccountantHome, http.StatusSeeOther)
		return
	}
	if !acct.IsAccountant() {
		http.Error(w, "Your role in this business can't open this page.", http.StatusForbidden)
		return
	}
	if reading && acceptsHTML(r) {
		renderShopMessage(w, http.StatusForbidden, "This page isn't part of an accountant's access",
			"You can open the reports, books, invoices, orders, purchases and business settings. Ask the owner if you need something else.",
			AccountantHome, "Open the reports")
		return
	}
	text := "An accountant can read the books but can't change this. Nothing was saved."
	if reading {
		text = "This isn't part of an accountant's access."
	}
	formProblem(w, r, http.StatusForbidden, "Nothing was saved", text)
}
