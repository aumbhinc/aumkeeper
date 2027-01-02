package handlers

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5/pgxpool"
)

// PurchaseBuyPath records a delivery and its invoice in one step (#1733).
const PurchaseBuyPath = "/purchasing/buy"

const (
	buyRows    = 5   // rows the form starts with, and adds at a time
	maxBuyRows = 200 // lines an order may have
	buyOwed    = "owed"
)

func init() {
	purchasingNotices["boughtPaid"] = "Purchase recorded. The products are in stock at their new cost, and the bill is recorded and paid."
	purchasingNotices["boughtOwed"] = "Purchase recorded. The products are in stock at their new cost, and the bill is recorded as owed to the supplier."
	purchasingNotices["boughtDup"] = "That purchase was already recorded, so nothing changed."
}

// PurchaseBuyHandler is the one-step purchase for owners and admins:
//
//	GET  /purchasing/buy   the form, and /purchasing/buy/example a small file
//	POST /purchasing/buy   action=open     the form filled in from an invoice Aum read
//	                       action=file     the same from the supplier's CSV or Excel file
//	                       action=rows     the form with more rows
//	                       action=edit     back from the check screen
//	                       action=check    the check screen; records nothing
//	                       action=confirm  records it, once per form
//
// Everything is recorded by repository.RecordPurchase, and the order's own
// page takes over from there.
type PurchaseBuyHandler struct {
	Renderer *render.Renderer
	Pool     *pgxpool.Pool
	Location *time.Location
}

func NewPurchaseBuyHandler(r *render.Renderer, pool *pgxpool.Pool, loc *time.Location) *PurchaseBuyHandler {
	return &PurchaseBuyHandler{Renderer: r, Pool: pool, Location: loc}
}

// Register adds the routes, each wrapped (sign-in) by wrap.
func (h *PurchaseBuyHandler) Register(mux Router, wrap func(http.Handler) http.Handler) {
	for _, p := range []string{"GET " + PurchaseBuyPath, "POST " + PurchaseBuyPath, "GET " + PurchaseBuyExamplePath} {
		mux.Handle(p, wrap(h))
	}
}

func (h *PurchaseBuyHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	acct, ok := AccountFrom(r.Context())
	if !ok || acct.Workspace == nil || !acct.CanManageTeam() {
		http.Error(w, "Only the workspace owner or an admin can record a purchase.", http.StatusForbidden)
		return
	}
	if h.Pool == nil {
		http.Error(w, "Purchasing is unavailable right now. Please try again.", http.StatusServiceUnavailable)
		return
	}
	if r.URL.Path == PurchaseBuyExamplePath {
		h.example(w)
		return
	}
	if r.Method != http.MethodPost {
		h.form(w, r, http.StatusOK, "", render.PurchaseBuyView{Token: newFormToken(), OfferFile: true})
		return
	}
	if isMultipart(r) {
		h.file(w, r)
		return
	}
	// 200 lines filled in, or left out with what the invoice says of them.
	r.Body = http.MaxBytesReader(w, r.Body, 512<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "Invalid form submission.", http.StatusBadRequest)
		return
	}
	switch r.PostFormValue("action") {
	case "open":
		h.open(w, r)
	case "rows", "edit":
		v, err := h.typed(r)
		if err != nil {
			h.unavailable(w, "read form", err)
			return
		}
		if r.PostFormValue("action") == "rows" {
			v.Lines = append(v.Lines, make([]render.PurchaseBuyLine, buyRows)...)
		}
		h.form(w, r, http.StatusOK, "", v)
	case "check":
		h.check(w, r)
	case "confirm":
		h.confirm(w, r, acct)
	default:
		http.Error(w, "Invalid form submission.", http.StatusBadRequest)
	}
}

func (h *PurchaseBuyHandler) unavailable(w http.ResponseWriter, what string, err error) {
	log.Printf("❌ Purchase %s: %v", what, err)
	http.Error(w, "Purchasing is unavailable right now. Please try again.", http.StatusInternalServerError)
}

// formAt is the i-th value of a repeated field, or "".
func formAt(r *http.Request, name string, i int) string {
	if vals := r.PostForm[name]; i < len(vals) {
		return strings.TrimSpace(vals[i])
	}
	return ""
}

// typed reads the form back as it was sent, from either screen: the form
// names products in words (item), with the id beside those the server filled
// in (product); the check screen and Aum send ids only.
func (h *PurchaseBuyHandler) typed(r *http.Request) (render.PurchaseBuyView, error) {
	v := render.PurchaseBuyView{Token: cmp.Or(buyKey(r), newFormToken()), SupplierName: strings.TrimSpace(r.PostFormValue("supplierName")),
		Invoice: strings.TrimSpace(r.PostFormValue("invoice")), Total: strings.TrimSpace(r.PostFormValue("total")), Tax: strings.TrimSpace(r.PostFormValue("tax")),
		Ahead: r.PostFormValue("ahead") == "yes", AheadReason: strings.TrimSpace(r.PostFormValue("aheadReason")),
		Pay: r.PostFormValue("pay"), FromInvoice: r.PostFormValue("from") == "invoice", FromFile: r.PostFormValue("from") == "file", Counts: buyCounts(r), Settled: buySettled(r), LeftOut: leftOut(r)}
	v.SupplierID, _ = strconv.ParseInt(r.PostFormValue("supplier"), 10, 64)
	_, named := r.PostForm["item"]
	for i := range min(max(len(r.PostForm["item"]), len(r.PostForm["product"])), maxBuyRows) {
		l := render.PurchaseBuyLine{Item: formAt(r, "item", i), Units: formAt(r, "units", i), CaseUnits: formAt(r, "caseUnits", i), Cost: formAt(r, "cost", i)}
		if id, err := strconv.Atoi(formAt(r, "product", i)); err == nil && id > 0 {
			l.ProductID = id
		}
		if !named && l.ProductID != 0 {
			p, ok, err := h.product(r, l.ProductID)
			if err != nil {
				return v, err
			}
			if ok {
				l.Item = buyLabel(p)
			} else {
				l.ProductID = 0
			}
		}
		v.Lines = append(v.Lines, l)
	}
	return v, nil
}

// buyKey is the form's one-time key, or "" when it is not one.
func buyKey(r *http.Request) string {
	k := poFormKey(r)
	if len(k) > 32 || strings.Trim(k, "0123456789abcdef") != "" {
		return ""
	}
	return k
}

// leftOut lists the invoice lines that were not filled in: by their printed
// name from Aum, and from a file with what it says and why.
func leftOut(r *http.Request) []string {
	var out []string
	for _, s := range r.PostForm["left"] {
		if s = clip(strings.Join(strings.Fields(s), " "), maxLeftText); s != "" && len(out) < maxBuyRows {
			out = append(out, s)
		}
	}
	return out
}

func clip(s string, n int) string {
	if utf8.RuneCountInString(s) > n {
		return string([]rune(s)[:n])
	}
	return s
}

// sameWords compares text whatever its spaces, no-break ones included.
func sameWords(a, b string) bool { return slices.Equal(strings.Fields(a), strings.Fields(b)) }

func buyLabel(p domain.Product) string { return fmt.Sprintf("%s (%s)", p.Name, p.SKU) }

// product reads one of this business's active products.
func (h *PurchaseBuyHandler) product(r *http.Request, id int) (domain.Product, bool, error) {
	p, err := repository.NewProductRepository(repository.New(h.Pool)).Get(r.Context(), workspaceID(r), id)
	if errors.Is(err, repository.ErrNotFound) {
		return domain.Product{}, false, nil
	}
	return p, err == nil && p.Status == domain.ProductStatusActive, err
}

// open fills the form in from an invoice Aum read (#572). Nothing in the
// request is trusted: products are looked up in this business, and figures
// are read again when the form is checked.
func (h *PurchaseBuyHandler) open(w http.ResponseWriter, r *http.Request) {
	v, err := h.typed(r)
	if err != nil {
		h.unavailable(w, "open", err)
		return
	}
	v.FromInvoice, v.FromFile = true, false
	h.fill(w, r, v)
}

// fill shows a new form with an invoice's supplier, number and lines. Lines
// that can't go in as they are, are listed as left out.
func (h *PurchaseBuyHandler) fill(w http.ResponseWriter, r *http.Request, v render.PurchaseBuyView) {
	v.Token, v.SupplierID, v.Ahead, v.AheadReason, v.Pay = newFormToken(), 0, false, "", ""
	v.SupplierName = clip(strings.Join(strings.Fields(v.SupplierName), " "), 120)
	v.Invoice = clip(v.Invoice, 80)
	supplier, archived, err := repository.SupplierByName(r.Context(), h.Pool, workspaceID(r), v.SupplierName)
	if err != nil {
		h.unavailable(w, "open", err)
		return
	}
	if supplier != 0 && !archived {
		v.SupplierID, v.SupplierName = supplier, ""
	}
	if _, ok := poParseCents(v.Total); !ok {
		v.Total = ""
	}
	lines := v.Lines
	v.Lines = nil
	for _, l := range lines {
		if l.Item == "" {
			v.LeftOut = append(v.LeftOut, "A line whose product is no longer active in your catalog")
			continue
		}
		size, ok := parseCase(l.CaseUnits)
		c, rounded, okCost := roundCost(l.Cost)
		// What one case cost is only ever what the invoice says.
		if !ok || size > 1 && (!okCost || rounded) {
			what := "how many are in a case isn't clear"
			if ok {
				what = "the cost of one case isn't in whole cents"
			}
			v.LeftOut = append(v.LeftOut, fmt.Sprintf("%s: %s", l.Item, what))
			continue
		}
		if size == 1 {
			l.CaseUnits = ""
		}
		if !okCost {
			l.Cost = ""
		} else {
			l.Cost = plainCents(c)
			if rounded {
				v.Notes = append(v.Notes, fmt.Sprintf("The case price of %s doesn't divide into whole cents, so its unit cost is rounded to %s. The bill can then differ from the lines by a few cents.",
					l.Item, signedAmount(businessCurrency(r), c)))
			}
		}
		v.Lines = append(v.Lines, l)
	}
	h.form(w, r, http.StatusOK, "", v)
}

// roundCost reads a unit cost worked out from a case, which may have more
// than two decimals, to the nearest cent, and says whether that changed it.
func roundCost(s string) (cents int64, rounded, ok bool) {
	whole, frac, _ := strings.Cut(s, ".")
	if len(frac) <= 2 {
		cents, ok = poParseCents(s)
		return cents, false, ok
	}
	if len(frac) > 6 || strings.Trim(frac, "0123456789") != "" {
		return 0, false, false
	}
	if cents, ok = poParseCents(whole + "." + frac[:2]); !ok {
		return 0, false, false
	}
	if frac[2] >= '5' {
		cents++
	}
	return cents, strings.Trim(frac[2:], "0") != "", true
}

// form shows the form with what v holds.
func (h *PurchaseBuyHandler) form(w http.ResponseWriter, r *http.Request, status int, errMsg string, v render.PurchaseBuyView) {
	ctx, ws := r.Context(), workspaceID(r)
	v.Error, v.Check = errMsg, nil
	suppliers, err := repository.ListSuppliers(ctx, h.Pool, ws, false)
	if err != nil {
		h.unavailable(w, "suppliers", err)
		return
	}
	for _, s := range suppliers {
		v.Suppliers = append(v.Suppliers, render.SupplierRow{ID: s.ID, Name: s.Name})
	}
	products, err := repository.PurchasableProducts(ctx, h.Pool, ws)
	if err != nil {
		h.unavailable(w, "products", err)
		return
	}
	for _, p := range products {
		v.Products = append(v.Products, buyLabel(domain.Product{Name: p.Name, SKU: p.SKU}))
	}
	if len(products) >= repository.PurchasableLimit {
		if v.ProductsInAll, err = repository.PurchasableCount(ctx, h.Pool, ws); err != nil {
			h.unavailable(w, "products", err)
			return
		}
	}
	accounts, err := repository.PayAccounts(ctx, h.Pool, ws)
	if err != nil {
		h.unavailable(w, "pay accounts", err)
		return
	}
	for _, a := range accounts {
		v.PayAccounts = append(v.PayAccounts, render.PayAccountOption{ID: a.ID, Name: a.Name})
	}
	for len(v.Lines) < buyRows {
		v.Lines = append(v.Lines, render.PurchaseBuyLine{})
	}
	v.Lines = v.Lines[:min(len(v.Lines), maxBuyRows)]
	v.TaxForm = buyTax(r)
	h.render(w, r, status, v)
}

func (h *PurchaseBuyHandler) render(w http.ResponseWriter, r *http.Request, status int, v render.PurchaseBuyView) {
	w.Header().Set("Cache-Control", "private, no-store")
	h.Renderer.RenderStatus(w, status, "purchase_buy", &render.RenderData{
		Account: accountFor(r), Title: "Record a purchase", Description: "Receive a delivery and record its bill in one step",
		Page: "products", PurchaseBuy: v,
	})
}

// purchaseTreatment is how the business treats tax on purchases now.
func purchaseTreatment(r *http.Request) string {
	if acct, ok := AccountFrom(r.Context()); ok && acct.Workspace != nil {
		return cmp.Or(acct.Workspace.PurchaseTax, domain.PurchaseTaxUnset)
	}
	return domain.PurchaseTaxUnset
}

// buyTax is the tax part of the form, as the order page's bill form asks.
func buyTax(r *http.Request) *render.BillTaxForm {
	switch t := purchaseTreatment(r); t {
	case domain.PurchaseTaxRecoverable:
		return &render.BillTaxForm{Treatment: t, Effect: "It is kept apart, to claim back, and is not part of what your stock cost."}
	case domain.PurchaseTaxInCost:
		return &render.BillTaxForm{Treatment: t, Effect: "It stays part of what your stock cost."}
	}
	return nil
}

// buyLine is a line that can be recorded.
type buyLine struct {
	product domain.Product
	units   int // cases when size is above 1
	size    int // units in a case, 1 for single units
	cents   int64
}

// buyRequest is a checked form.
type buyRequest struct {
	in       repository.DirectPurchaseInput
	lines    []buyLine
	supplier string
	isNew    bool
	paidFrom string
	sum      int64
}

// parse checks the form. msg says what the owner has to correct, "" when it
// can be recorded; err is a fault of ours.
func (h *PurchaseBuyHandler) parse(r *http.Request) (q buyRequest, msg string, err error) {
	ctx, ws, cur := r.Context(), workspaceID(r), businessCurrency(r)
	in := &q.in
	if in.Key = buyKey(r); in.Key == "" {
		return q, "This form expired. Check it and send it again.", nil
	}
	// The supplier.
	in.SupplierName = strings.Join(strings.Fields(r.PostFormValue("supplierName")), " ")
	chosen := strings.TrimSpace(r.PostFormValue("supplier"))
	switch {
	case chosen != "" && in.SupplierName != "":
		return q, "Choose a supplier from the list or type a new name, not both.", nil
	case chosen == "" && in.SupplierName == "":
		return q, "Choose the supplier, or type a new supplier's name.", nil
	case utf8.RuneCountInString(in.SupplierName) > 120:
		return q, "The supplier's name is too long. Keep it under 120 characters.", nil
	}
	suppliers, err := repository.ListSuppliers(ctx, h.Pool, ws, false)
	if err != nil {
		return q, "", err
	}
	if chosen != "" {
		in.SupplierID, _ = strconv.ParseInt(chosen, 10, 64)
		i := slices.IndexFunc(suppliers, func(s repository.Supplier) bool { return s.ID == in.SupplierID })
		if i < 0 {
			return q, "Choose one of your current suppliers.", nil
		}
		q.supplier = suppliers[i].Name
	} else {
		q.supplier, q.isNew = in.SupplierName, true
		id, archived, err := repository.SupplierByName(ctx, h.Pool, ws, in.SupplierName)
		if err != nil {
			return q, "", err
		}
		if archived {
			return q, fmt.Sprintf("You archived a supplier called %s. Restore it from Suppliers, or use another name.", in.SupplierName), nil
		}
		if i := slices.IndexFunc(suppliers, func(s repository.Supplier) bool { return s.ID == id }); i >= 0 {
			q.supplier, q.isNew = suppliers[i].Name, false
		}
	}

	// The lines.
	names := r.PostForm["item"]
	byID := len(names) == 0
	if byID {
		names = r.PostForm["product"]
	}
	if len(names) > maxBuyRows {
		return q, fmt.Sprintf("A purchase can have at most %d lines.", maxBuyRows), nil
	}
	for i, name := range names {
		name = strings.TrimSpace(name)
		units, cost, caseUnits := formAt(r, "units", i), formAt(r, "cost", i), formAt(r, "caseUnits", i)
		if name == "" && units == "" && cost == "" && caseUnits == "" {
			continue // an unused row
		}
		if name == "" {
			return q, fmt.Sprintf(lineProductMessage, i+1), nil
		}
		// The id beside a row the server filled in counts while the row still
		// names that product; anything typed is looked up.
		var p domain.Product
		ok := false
		if id, err := strconv.Atoi(formAt(r, "product", i)); err == nil && id > 0 {
			if p, ok, err = h.product(r, id); err != nil {
				return q, "", err
			}
			ok = ok && (byID || sameWords(name, buyLabel(p)))
		}
		if !ok && !byID {
			ids, err := repository.PurchaseProductsNamed(ctx, h.Pool, ws, name)
			if err != nil {
				return q, "", err
			}
			if len(ids) > 1 {
				return q, fmt.Sprintf("More than one of your products is called “%s”. Pick it from the list, or type its SKU.", clip(name, 80)), nil
			}
			if len(ids) == 1 {
				if p, ok, err = h.product(r, ids[0]); err != nil {
					return q, "", err
				}
			}
		}
		if !ok {
			if byID {
				return q, fmt.Sprintf(lineInactiveMessage, i+1), nil
			}
			return q, fmt.Sprintf("“%s” is not an active product in your catalog. Pick it from the list, or add it under Products first.", clip(name, 80)), nil
		}
		size, ok := parseCase(caseUnits)
		if !ok {
			return q, fmt.Sprintf(caseSizeMessage, p.Name), nil
		}
		word, one := "units", "one unit"
		if size > 1 {
			word, one = "cases", "one case"
		}
		n, err := strconv.Atoi(units)
		if err != nil || n <= 0 || n > repository.MaxReceiptUnits {
			return q, fmt.Sprintf("Enter how many %s of %s arrived, as a whole number above zero.", word, p.Name), nil
		}
		if size > 1 && tooManyUnits(n, size) {
			return q, fmt.Sprintf(caseTotalMessage, p.Name), nil
		}
		cents, ok := poParseCents(cost)
		if !ok {
			return q, fmt.Sprintf("Enter what %s of %s cost, such as 3.00.", one, p.Name), nil
		}
		if cents > maxBuyCents/int64(n) {
			return q, fmt.Sprintf("The cost of %s is too large. Check its %s and what %s cost.", p.Name, word, one), nil
		}
		if slices.ContainsFunc(q.lines, func(l buyLine) bool { return l.product.ID == p.ID && l.size != size }) {
			return q, fmt.Sprintf(caseTwiceMessage, p.Name, "purchase", "purchase", ", with its share of the bill and the invoice number with -2 after it"), nil
		}
		if slices.ContainsFunc(q.lines, func(l buyLine) bool { return l.product.ID == p.ID }) {
			return q, fmt.Sprintf("%s is on more than one line. Put all its units on one line.", p.Name), nil
		}
		q.lines = append(q.lines, buyLine{product: p, units: n, size: size, cents: cents})
		in.Lines = append(in.Lines, repository.POLineInput{ProductID: p.ID, Units: n, UnitCostCents: cents, PackUnits: size})
		if q.sum += int64(n) * cents; q.sum > maxBuyCents {
			return q, "The purchase is too large. Check the units and unit costs.", nil
		}
	}
	if len(q.lines) == 0 {
		return q, "Add at least one product that arrived.", nil
	}

	// The bill.
	in.InvoiceRef = strings.Join(strings.Fields(r.PostFormValue("invoice")), " ")
	if utf8.RuneCountInString(in.InvoiceRef) > repository.MaxPurchaseInvoice {
		return q, fmt.Sprintf("The invoice number is too long. It can have at most %d characters.", repository.MaxPurchaseInvoice), nil
	}
	total, ok := poParseCents(strings.TrimSpace(r.PostFormValue("total")))
	if !ok || total <= 0 || total > maxBuyCents {
		return q, fmt.Sprintf("Enter the bill's total as printed on the invoice. The lines add up to %s.", signedAmount(cur, q.sum)), nil
	}
	in.BillCents, in.TaxTreatment = total, purchaseTreatment(r)
	inline := businessTax(r).Inline()
	if cmp.Or(r.PostFormValue("treatment"), domain.PurchaseTaxUnset) != in.TaxTreatment {
		return q, fmt.Sprintf("How %s on purchases is treated changed in Business settings after this page opened. Check the form and send it again.", inline), nil
	}
	if typed := strings.TrimSpace(r.PostFormValue("tax")); typed != "" && in.TaxTreatment != domain.PurchaseTaxUnset {
		c, ok := poParseCents(typed)
		if !ok {
			return q, fmt.Sprintf("Enter the %s on the bill, such as 3.00, or leave it blank.", inline), nil
		}
		if c > total {
			return q, fmt.Sprintf("The %s can't be more than the bill's total.", inline), nil
		}
		in.TaxCents = &c
	}
	in.AcceptAhead = r.PostFormValue("ahead") == "yes"
	in.AheadReason = strings.Join(strings.Fields(r.PostFormValue("aheadReason")), " ")
	if utf8.RuneCountInString(in.AheadReason) > 200 {
		return q, "The reason is too long. Keep it under 200 characters.", nil
	}

	// Paid or owed: never assumed.
	switch pay := r.PostFormValue("pay"); pay {
	case "":
		return q, "Say whether the bill is paid now, and from which account, or still owed.", nil
	case buyOwed:
	default:
		id, _ := strconv.ParseInt(pay, 10, 64)
		accounts, err := repository.PayAccounts(ctx, h.Pool, ws)
		if err != nil {
			return q, "", err
		}
		i := slices.IndexFunc(accounts, func(a repository.PayAccount) bool { return a.ID == id })
		if i < 0 {
			return q, "Choose the account you paid from, or say the bill is still owed.", nil
		}
		in.PayAccountID, q.paidFrom = id, accounts[i].Name
	}
	return q, "", nil
}

// maxBuyCents is the largest line, sum and bill the books take.
const maxBuyCents = 99_999_999_999

// over is how much of the bill is not covered by the lines, leaving out tax
// claimed back: below zero when the bill is for less.
func (q buyRequest) over() int64 {
	goods := q.in.BillCents
	if q.in.TaxCents != nil {
		goods -= domain.RecoverableTax(q.in.TaxTreatment, *q.in.TaxCents)
	}
	return goods - q.sum
}

func (h *PurchaseBuyHandler) check(w http.ResponseWriter, r *http.Request) {
	q, msg, err := h.parse(r)
	if err != nil {
		h.unavailable(w, "check", err)
		return
	}
	if msg != "" {
		h.again(w, r, msg)
		return
	}
	h.checkScreen(w, r, http.StatusOK, "", q)
}

// again shows the form as it was sent, with what to correct.
func (h *PurchaseBuyHandler) again(w http.ResponseWriter, r *http.Request, msg string) {
	v, err := h.typed(r)
	if err != nil {
		h.unavailable(w, "read form", err)
		return
	}
	h.form(w, r, http.StatusBadRequest, msg, v)
}

func (h *PurchaseBuyHandler) checkScreen(w http.ResponseWriter, r *http.Request, status int, errMsg string, q buyRequest) {
	ctx, ws, cur := r.Context(), workspaceID(r), businessCurrency(r)
	v, err := h.typed(r)
	if err != nil {
		h.unavailable(w, "check", err)
		return
	}
	v.Error, v.TaxForm = errMsg, buyTax(r)
	c := &render.PurchaseBuyCheck{Supplier: q.supplier, NewSupplier: q.isNew, Sum: signedAmount(cur, q.sum), Bill: signedAmount(cur, q.in.BillCents), PaidFrom: q.paidFrom,
		Today: config.BusinessDate(time.Now(), config.BusinessLocation(ctx, h.Location)).Format("Jan 2, 2006")}
	if q.in.TaxCents != nil {
		c.Tax = signedAmount(cur, *q.in.TaxCents)
	}
	if over := q.over(); over > 0 {
		c.Over = signedAmount(cur, over)
	} else if over < 0 {
		c.Under = signedAmount(cur, -over)
	}
	for _, l := range q.lines {
		c.Lines = append(c.Lines, buyCheckLine(r, l))
	}
	prior, err := repository.PurchaseByKey(ctx, h.Pool, ws, q.in.Key)
	switch {
	case err == nil:
		c.Order, c.OrderID, c.OrderReceived = prior.Label(), prior.ID, prior.Status == repository.POStatusReceived
		for _, l := range prior.Lines {
			// Some units arrived on it without all of them: say so, never
			// "nothing was received" (review of #1736).
			c.OrderPartReceived = c.OrderPartReceived || (!c.OrderReceived && l.ReceivedUnits > 0)
		}
	case !errors.Is(err, repository.ErrNotFound):
		h.unavailable(w, "check", err)
		return
	}
	supplier := q.in.SupplierID
	if supplier == 0 && !q.isNew {
		if supplier, _, err = repository.SupplierByName(ctx, h.Pool, ws, q.in.SupplierName); err != nil {
			h.unavailable(w, "check", err)
			return
		}
	}
	if q.isNew {
		near, err := repository.PossibleSupplierDuplicates(ctx, h.Pool, ws, repository.Supplier{Name: q.supplier})
		if err != nil {
			h.unavailable(w, "check", err)
			return
		}
		for _, d := range near {
			c.LooksLike = append(c.LooksLike, render.SupplierDuplicateRow{ID: d.Supplier.ID, Name: d.Supplier.Name})
		}
	}
	used, err := repository.InvoiceUsed(ctx, h.Pool, ws, supplier, q.in.InvoiceRef, prior.ID)
	if err != nil {
		h.unavailable(w, "check", err)
		return
	}
	c.UsedOnID, c.UsedOn, c.UsedUnbilled = used.OrderID, used.Label, used.Unbilled
	v.Check = c
	h.render(w, r, status, v)
}

func buyCheckLine(r *http.Request, l buyLine) render.PurchaseBuyCheckLine {
	cur, p := businessCurrency(r), l.product
	row := render.PurchaseBuyCheckLine{ProductID: p.ID, Name: p.Name, SKU: p.SKU, Units: l.units, CostValue: plainCents(l.cents),
		Cost: signedAmount(cur, l.cents), Total: signedAmount(cur, int64(l.units)*l.cents), UnitCost: unitOfCase(cur, l.cents, l.size),
		StockBefore: p.StockQuantity, StockAfter: p.StockQuantity + l.units*l.size, NotCounted: p.NotCounted}
	if l.size > 1 {
		row.CaseOf, row.Cases = l.size, casesText(l.units, l.size)
	}
	// The cost on file is one unit's in whole cents. A case at an unchanged
	// price leaves it rounded, so that is no change. Any other cost is compared
	// by the case, exactly.
	old := domain.Cents(p.Cost)
	oldCase := old * int64(l.size)
	if old == unitCents(l.cents, l.size) {
		return row
	}
	row.NoCost = old <= 0
	if !row.NoCost {
		row.OldCost = signedAmount(cur, old)
	}
	if domain.Cents(p.Price) <= 0 {
		return row
	}
	row.Price = signedAmount(cur, domain.Cents(p.Price))
	kept := keptPrice(r, p.Price, p.Tax)
	now, ok := margin(kept, float64(l.cents)/100/float64(l.size))
	if !ok {
		return row
	}
	row.Margin = strconv.Itoa(now) + "%"
	if before, ok := margin(kept, p.Cost); ok && !row.NoCost {
		row.OldMargin = strconv.Itoa(before) + "%"
	}
	row.MarginDrop = !row.NoCost && l.cents > oldCase
	return row
}

func (h *PurchaseBuyHandler) confirm(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	q, msg, err := h.parse(r)
	if err != nil {
		h.unavailable(w, "confirm", err)
		return
	}
	if msg != "" {
		// A form sent again after its purchase was recorded shows the
		// purchase, not an invitation to enter it anew.
		if o, err := repository.PurchaseByKey(r.Context(), h.Pool, workspaceID(r), q.in.Key); err == nil {
			h.order(w, r, o.ID, http.StatusConflict, "This form already recorded the purchase below, and this time it couldn't be read again: "+msg)
			return
		}
		h.again(w, r, msg)
		return
	}
	// Once begun, finish: a phone that loses its connection must not leave
	// an order with nothing received.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), time.Minute)
	defer cancel()
	res, err := repository.RecordPurchase(ctx, h.Pool, workspaceID(r), q.in, acct.User)
	switch {
	case err == nil:
		done := "boughtOwed"
		if res.Paid {
			done = "boughtPaid"
		}
		if res.Repeated {
			done = "boughtDup"
		}
		http.Redirect(w, r, fmt.Sprintf("%s/orders/%d?done=%s", PurchasingPath, res.Order.ID, done), http.StatusSeeOther)
	case errors.Is(err, repository.ErrNotManager):
		http.Error(w, "Only the workspace owner or an admin can record a purchase.", http.StatusForbidden)
	case errors.Is(err, repository.ErrSupplierInvoiceUsed) && res.Failed == repository.PurchaseStepReceive:
		h.checkScreen(w, r, http.StatusConflict, "This invoice is already recorded on another order, so nothing was received.", q)
	case res.Failed != "":
		status, msg := buyRefused(r, res, err, q.in.PayAccountID != 0)
		h.order(w, r, res.Order.ID, status, msg)
	case errors.Is(err, repository.ErrSupplierInvoiceUsed):
		h.checkScreen(w, r, http.StatusConflict, "That invoice number is already recorded for this supplier, so this purchase wasn't recorded.", q)
	case errors.Is(err, repository.ErrPurchaseBusy):
		h.checkScreen(w, r, http.StatusConflict, "This supplier's invoice is being recorded from another form right now, so this one wasn't. Wait a moment, then press Confirm again.", q)
	case errors.Is(err, repository.ErrPurchasePool):
		h.checkScreen(w, r, http.StatusServiceUnavailable, "We can't record this purchase right now, so nothing was recorded. Please try again later.", q)
	case errors.Is(err, repository.ErrPOKey):
		h.again(w, r, "This form expired. Check it and send it again.")
	case errors.Is(err, repository.ErrBillExceedsReceived):
		h.checkScreen(w, r, http.StatusConflict, "The bill is for more than the products that arrived, so nothing was recorded. Go back and correct it, or tick that the whole bill is right and say why."+billTooHighHint(acct.Workspace), q)
	case errors.Is(err, repository.ErrBillAheadReason):
		h.checkScreen(w, r, http.StatusBadRequest, "Say why the bill is for more than the products.", q)
	case errors.Is(err, repository.ErrPOProduct), errors.Is(err, repository.ErrSupplierArchived), errors.Is(err, repository.ErrSupplierName),
		errors.Is(err, repository.ErrNotFound), errors.Is(err, repository.ErrPayAccount), errors.Is(err, repository.ErrBillTaxChanged):
		h.again(w, r, "A product, the supplier, the account or a business setting changed while you were checking, so the purchase wasn't recorded."+buyAdded(res, q)+" Check the form and send it again.")
	default:
		log.Println("❌ Purchase record:", err)
		h.checkScreen(w, r, http.StatusInternalServerError, "The purchase could not be saved."+buyAdded(res, q)+" Press Confirm again: nothing is recorded twice.", q)
	}
}

// buyAdded says that the new supplier stays when the purchase then failed.
func buyAdded(res repository.DirectPurchase, q buyRequest) string {
	if !res.SupplierAdded {
		return ""
	}
	return fmt.Sprintf(" %s was added to your suppliers.", q.supplier)
}

// order hands over to the order's own page, which offers what is left to do.
func (h *PurchaseBuyHandler) order(w http.ResponseWriter, r *http.Request, id int64, status int, msg string) {
	NewPurchasingHandler(h.Renderer, h.Pool, h.Location).order(w, r, id, status, msg, nil)
}

// buyRefused says which step was refused, why, and what already stands. paying
// is set when the form said the bill is paid.
func buyRefused(r *http.Request, res repository.DirectPurchase, err error, paying bool) (int, string) {
	inline := businessTax(r).Inline()
	if errors.Is(err, repository.ErrPurchaseFormUsed) {
		return http.StatusConflict, "This form already recorded the purchase below, with other details, so nothing new was recorded. To record another delivery, start a new purchase."
	}
	status, why := http.StatusConflict, ""
	switch {
	case errors.Is(err, repository.ErrSupplierInvoiceUsed):
		why = "that invoice number is already recorded for this supplier. If it is the same delivery, it is now in stock twice, and its bill must not be recorded again. If it is another delivery, record its bill below with its own number."
	case errors.Is(err, repository.ErrBillPeriodClosed), errors.Is(err, repository.ErrPayPeriodClosed):
		why = "your books are closed for today's date. Reopen the period first."
	case errors.Is(err, repository.ErrPurchaseBilled):
		why = "the order already has a bill, recorded on this page."
	case errors.Is(err, repository.ErrBillExceedsReceived), errors.Is(err, repository.ErrBillAheadReason):
		why = "it is for more than has arrived on the order."
	case errors.Is(err, repository.ErrBillTaxChanged):
		why = fmt.Sprintf("how %s on purchases is treated changed in Business settings.", inline)
	case errors.Is(err, repository.ErrBillTaxAccount):
		why = "your books can't take this tax: account 1205, Tax recoverable on purchases, is archived or used for something else. Ask your accountant."
	case errors.Is(err, repository.ErrNoInventoryAccount):
		why = "your books have no active inventory or accounts payable account. Ask your accountant."
	case errors.Is(err, repository.ErrBeforeBill):
		why = "the bill is dated after today. You can pay it on or after the bill date."
	case errors.Is(err, repository.ErrPayMoreThanOwed):
		why = "less than the whole bill is still owed."
	case errors.Is(err, repository.ErrPayAccount):
		why = "that account can't be paid from any more."
	case errors.Is(err, repository.ErrPayKeyUsed):
		why = "this form already recorded a different payment."
	case errors.Is(err, repository.ErrOverReceipt), errors.Is(err, repository.ErrPOState):
		why = "the order was changed on this page in the meantime."
	case errors.Is(err, repository.ErrReceiptQuantity):
		why = "a product's stock would become too large."
	default:
		log.Printf("❌ Purchase %s (order %d): %v", res.Failed, res.Order.ID, err)
		status, why = http.StatusInternalServerError, "something went wrong on our side."
	}
	switch res.Failed {
	case repository.PurchaseStepBill:
		msg := "The products are in stock, but the bill wasn't recorded: " + why
		if paying {
			msg += " The payment wasn't recorded either."
		}
		if errors.Is(err, repository.ErrSupplierInvoiceUsed) {
			return status, msg
		}
		if errors.Is(err, repository.ErrPurchaseBilled) {
			return status, msg + " Look at what is still owed below."
		}
		return status, msg + " Record what is missing below."
	case repository.PurchaseStepPay:
		return status, "The products are in stock and the bill is recorded, but the payment wasn't: " + why + " Look at what is still owed below."
	}
	next := " Receive it below, then record its bill."
	if res.Order.Status == repository.POStatusDraft {
		next = " Approve it and receive it below, then record its bill."
	}
	return status, "The order is saved, but the delivery wasn't received, so stock hasn't changed: " + why + next
}
