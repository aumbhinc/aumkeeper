package handlers

import (
	"cmp"
	"encoding/csv"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5/pgxpool"
)

// PayablesPath is what is owed to suppliers.
const PayablesPath = "/purchasing/payables"

// noSupplier is what a bill in accounts payable is listed under when no
// supplier is on record for it.
const noSupplier = "No supplier recorded"

// PayablesHandler shows what the business owes its suppliers and records
// payments and credits against their bills (#1732). Owners and admins
// record; an accountant reads. It is a thin layer over
// internal/repository/payables_pages.go:
//
//	GET  /purchasing/payables                    open bills by supplier and age
//	GET  /purchasing/payables.csv                the same figures
//	POST /purchasing/payables/pay                one payment across a supplier's bills
//	POST /purchasing/payables/credit             a supplier's credit against one bill
//	GET  /purchasing/suppliers/{id}/statement    one supplier's statement
type PayablesHandler struct {
	Renderer *render.Renderer
	Pool     *pgxpool.Pool
	Location *time.Location
}

func NewPayablesHandler(r *render.Renderer, pool *pgxpool.Pool, loc *time.Location) *PayablesHandler {
	return &PayablesHandler{Renderer: r, Pool: pool, Location: loc}
}

// Register adds the routes, each wrapped (sign-in) by wrap.
func (h *PayablesHandler) Register(mux Router, wrap func(http.Handler) http.Handler) {
	for _, p := range []string{
		"GET " + PayablesPath,
		"GET " + PayablesPath + ".csv",
		"POST " + PayablesPath + "/pay",
		"POST " + PayablesPath + "/credit",
		"GET " + PurchasingPath + "/suppliers/{id}/statement",
	} {
		mux.Handle(p, wrap(h))
	}
}

var payablesNotices = map[string]string{
	"paid":        "Payment recorded. Each bill you ticked is down by its amount.",
	"paidDup":     "That payment was already recorded, so nothing changed.",
	"credited":    "Credit recorded. What you owe on that bill is down by the credit.",
	"creditedDup": "That credit was already recorded, so nothing changed.",
}

const payablesForbidden = "Only the workspace owner or an admin can manage purchasing."

func (h *PayablesHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	acct, ok := AccountFrom(r.Context())
	if !ok || acct.Workspace == nil || !mayUseBooks(r, acct) {
		http.Error(w, payablesForbidden, http.StatusForbidden)
		return
	}
	if h.Pool == nil {
		http.Error(w, "Purchasing is unavailable right now. Please try again.", http.StatusServiceUnavailable)
		return
	}
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, 256<<10)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "Invalid form submission.", http.StatusBadRequest)
			return
		}
	}
	switch path := strings.TrimSuffix(r.URL.Path, "/"); {
	case path == PayablesPath:
		h.page(w, r, http.StatusOK, "", nil)
	case path == PayablesPath+".csv":
		h.csv(w, r)
	case path == PayablesPath+"/pay" && r.Method == http.MethodPost:
		h.pay(w, r, acct)
	case path == PayablesPath+"/credit" && r.Method == http.MethodPost:
		h.credit(w, r, acct)
	case strings.HasSuffix(path, "/statement"):
		h.statement(w, r)
	default:
		http.NotFound(w, r)
	}
}

// today is the business's calendar date.
func (h *PayablesHandler) today(r *http.Request) time.Time {
	return config.BusinessDate(time.Now(), config.BusinessLocation(r.Context(), h.Location))
}

// dateFrom reads a date from the address: def when it is blank, and a
// message when it isn't a date, or is after today, when nothing has
// happened yet.
func (h *PayablesHandler) dateFrom(r *http.Request, name string, def, today time.Time) (time.Time, string) {
	typed := strings.TrimSpace(r.URL.Query().Get(name))
	if typed == "" {
		return def, ""
	}
	d, err := time.Parse(time.DateOnly, typed)
	switch {
	case err != nil:
		return def, "Dates must look like 2026-12-31."
	case d.After(today):
		return def, "Choose today or an earlier date."
	}
	return d, ""
}

var payablesBuckets = [4]string{"0 to 30 days", "31 to 60 days", "61 to 90 days", "Over 90 days"}

// payablesTyped is a form that was refused, to show it again as typed.
type payablesTyped struct {
	supplier int64
	amounts  map[int64]string // by ticked bill
	account  int64
	bill     int64 // the credit form's bill
	credit   render.CreditForm
	key      string
}

// payablesBillLabel names a bill by its invoice number. One with no
// supplier on record is named by what the books say about it.
func payablesBillLabel(b repository.PayablesBill) string {
	switch {
	case b.ID == 0:
		return cmp.Or(b.Description, "Bill")
	case strings.TrimSpace(b.InvoiceRef) != "":
		return "Invoice " + b.InvoiceRef
	}
	return "Bill"
}

func daysOld(n int) string {
	switch n {
	case 0:
		return "today"
	case 1:
		return "1 day old"
	}
	return fmt.Sprintf("%d days old", n)
}

func (h *PayablesHandler) render(w http.ResponseWriter, r *http.Request, status int, template, title string, v render.PayablesView) {
	w.Header().Set("Cache-Control", "private, no-store")
	h.Renderer.RenderStatus(w, status, template, &render.RenderData{
		Account: accountFor(r), Title: title, Description: "What you owe suppliers, payments and credits",
		Page: "products", Payables: v,
	})
}

// page shows what is owed. typed is a refused form's values.
func (h *PayablesHandler) page(w http.ResponseWriter, r *http.Request, status int, errMsg string, typed *payablesTyped) {
	ctx, ws, cur := r.Context(), workspaceID(r), businessCurrency(r)
	today := h.today(r)
	asOf, bad := h.dateFrom(r, "asOf", today, today)
	if bad != "" && errMsg == "" {
		status, errMsg = http.StatusBadRequest, bad
	}
	rep, err := repository.Payables(ctx, h.Pool, ws, asOf)
	acct, _ := AccountFrom(ctx)
	record := acct.CanManageTeam() && asOf.Equal(today)
	var accounts []repository.PayAccount
	if err == nil && record && len(rep.Suppliers) > 0 {
		accounts, err = repository.PayAccounts(ctx, h.Pool, ws)
	}
	if err != nil {
		log.Println("❌ Payables:", err)
		http.Error(w, "What you owe is unavailable right now. Please try again.", http.StatusInternalServerError)
		return
	}
	buckets := func(b repository.PayablesBuckets) (out []render.PayablesBucket) {
		for i, c := range b {
			out = append(out, render.PayablesBucket{Label: payablesBuckets[i], Amount: signedAmount(cur, c), Any: c != 0})
		}
		return out
	}
	diff := rep.BooksCents - rep.Total
	v := render.PayablesView{Notice: payablesNotices[r.URL.Query().Get("done")], Error: errMsg,
		AsOf: asOf.Format(time.DateOnly), AsOfLabel: asOf.Format("Jan 2, 2006"), Today: today.Format(time.DateOnly), Past: asOf.Before(today),
		Total: signedAmount(cur, rep.Total), Buckets: buckets(rep.Buckets),
		Books: signedAmount(cur, rep.BooksCents), Difference: cur.Cents(abs64(diff)), Differs: diff != 0, BooksMore: diff > 0}
	if errMsg != "" {
		v.Notice = ""
	}
	for _, a := range accounts {
		v.PayAccounts = append(v.PayAccounts, render.PayAccountOption{ID: a.ID, Name: a.Name})
	}
	for _, c := range repository.SupplierCreditReasons {
		v.CreditReasons = append(v.CreditReasons, render.CreditReason{Code: c.Code, Label: c.Label})
	}
	for _, s := range rep.Suppliers {
		row := render.PayablesSupplier{ID: s.ID, Name: cmp.Or(s.Name, noSupplier), Archived: s.Archived,
			Total: signedAmount(cur, s.Total), Buckets: buckets(s.Buckets), Token: newFormToken()}
		again := typed != nil && typed.supplier != 0 && typed.supplier == s.ID
		if again {
			row.Account, row.Token = typed.account, cmp.Or(typed.key, row.Token)
		}
		for _, b := range s.Bills {
			bill := render.PayablesBill{ID: b.ID, POID: b.POID, Label: payablesBillLabel(b), Order: b.POLabel,
				Date: b.Date.Format("Jan 2, 2006"), Age: daysOld(b.Days), Old: b.Bucket > 0,
				Billed: signedAmount(cur, b.BilledCents), Owed: signedAmount(cur, b.OpenCents), Amount: plainCents(b.OpenCents)}
			if settled := b.PaidCents + b.CreditCents; settled != 0 {
				bill.Settled = signedAmount(cur, settled)
			}
			if b.TaxHeldCents > 0 {
				bill.TaxHeld = signedAmount(cur, b.TaxHeldCents)
			}
			if again {
				if a, ok := typed.amounts[b.ID]; ok {
					bill.Ticked, bill.Amount = true, a
				}
			}
			bill.Credit.Token = newFormToken()
			if typed != nil && typed.bill != 0 && typed.bill == b.ID {
				token := cmp.Or(typed.key, bill.Credit.Token)
				bill.Credit = typed.credit
				bill.Credit.Open, bill.Credit.Token = true, token
			}
			row.Bills = append(row.Bills, bill)
		}
		v.Suppliers = append(v.Suppliers, row)
	}
	h.render(w, r, status, "payables", "What you owe", v)
}

// csv is the page's rows and totals. The first column says what a row is,
// so a total is never added up as a bill.
func (h *PayablesHandler) csv(w http.ResponseWriter, r *http.Request) {
	today := h.today(r)
	asOf, bad := h.dateFrom(r, "asOf", today, today)
	if bad != "" {
		http.Error(w, bad, http.StatusBadRequest)
		return
	}
	rep, err := repository.Payables(r.Context(), h.Pool, workspaceID(r), asOf)
	if err != nil {
		log.Println("❌ Payables CSV:", err)
		http.Error(w, "The file could not be made. Please try again.", http.StatusInternalServerError)
		return
	}
	day, code := asOf.Format(time.DateOnly), businessCurrency(r).Code
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="what-you-owe-%s.csv"`, day))
	cw := csv.NewWriter(w)
	_ = cw.Write([]string{"Row", "As of", "Supplier", "Bill", "Order", "Bill date", "Days old", "Billed", "Paid", "Credits",
		payablesBuckets[0], payablesBuckets[1], payablesBuckets[2], payablesBuckets[3], "Owed", "Currency"})
	write := func(kind string, middle []string, b repository.PayablesBuckets, owed int64) {
		row := append([]string{kind, day}, middle...)
		for _, c := range b {
			row = append(row, csvMoney(c))
		}
		_ = cw.Write(append(row, csvMoney(owed), code))
	}
	for _, s := range rep.Suppliers {
		name := csvSafe(cmp.Or(s.Name, noSupplier))
		for _, b := range s.Bills {
			var aged repository.PayablesBuckets
			aged[b.Bucket] = b.OpenCents
			write("Bill", []string{name, csvSafe(payablesBillLabel(b)), b.POLabel, b.Date.Format(time.DateOnly), strconv.Itoa(b.Days),
				csvMoney(b.BilledCents), csvMoney(b.PaidCents), csvMoney(b.CreditCents)}, aged, b.OpenCents)
		}
		write("Supplier total", []string{name, "", "", "", "", "", "", ""}, s.Buckets, s.Total)
	}
	write("Total", make([]string, 8), rep.Buckets, rep.Total)
	for _, l := range []struct {
		kind  string
		cents int64
	}{{"Accounts payable in the books", rep.BooksCents}, {"Difference", rep.BooksCents - rep.Total}} {
		row := make([]string, 16)
		row[0], row[1], row[14], row[15] = l.kind, day, csvMoney(l.cents), code
		_ = cw.Write(row)
	}
	cw.Flush()
	if err := cw.Error(); err != nil {
		log.Println("❌ Payables CSV write:", err)
	}
}

// pay records one payment across the ticked bills of one supplier.
func (h *PayablesHandler) pay(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	supplier, _ := strconv.ParseInt(r.PostFormValue("supplier"), 10, 64)
	account, _ := strconv.ParseInt(r.PostFormValue("account"), 10, 64)
	typed := &payablesTyped{supplier: supplier, account: account, amounts: map[int64]string{}, key: poFormKey(r)}
	in := repository.SupplierPaymentInput{SupplierID: supplier, AccountID: account, Key: typed.key}
	badAmount := false
	for _, s := range r.PostForm["bill"] {
		id, err := strconv.ParseInt(s, 10, 64)
		if err != nil || id <= 0 {
			h.page(w, r, http.StatusBadRequest, "Tick the bills this payment is for.", typed)
			return
		}
		if _, twice := typed.amounts[id]; twice {
			continue
		}
		typed.amounts[id] = r.PostFormValue("amount-" + s)
		cents, ok := poParseCents(typed.amounts[id])
		badAmount = badAmount || !ok || cents <= 0
		in.Bills = append(in.Bills, repository.SupplierBillShare{BillID: id, Cents: cents})
	}
	const amountMsg = "For each bill you ticked, enter the amount paid, such as 20.00."
	if badAmount {
		h.page(w, r, http.StatusBadRequest, amountMsg, typed)
		return
	}
	res, err := repository.PaySupplier(r.Context(), h.Pool, workspaceID(r), in, acct.User)
	// What was typed comes back with its key, so trying again after a lost
	// answer can't pay twice. A key that is spent or missing is replaced.
	fail := func(code int, msg string) { h.page(w, r, code, msg, typed) }
	switch {
	case errors.Is(err, repository.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, repository.ErrNotManager):
		http.Error(w, payablesForbidden, http.StatusForbidden)
	case errors.Is(err, repository.ErrPayNoBills):
		fail(http.StatusBadRequest, "Tick the bills this payment is for.")
	case errors.Is(err, repository.ErrPayTooManyBills):
		fail(http.StatusBadRequest, "One payment can cover up to 100 bills. Tick fewer and record the rest as another payment.")
	case errors.Is(err, repository.ErrBillNotSuppliers):
		fail(http.StatusBadRequest, "One of those bills isn't from this supplier, so nothing was recorded.")
	case errors.Is(err, repository.ErrPayAccount):
		fail(http.StatusBadRequest, "Choose the account you paid from.")
	case errors.Is(err, repository.ErrPayAmount):
		fail(http.StatusBadRequest, amountMsg)
	case errors.Is(err, repository.ErrPayMoreThanOwed):
		fail(http.StatusConflict, "One of those amounts is more than is still owed on its bill, so nothing was recorded.")
	case errors.Is(err, repository.ErrBeforeBill):
		fail(http.StatusConflict, "A selected bill is dated after today. Nothing was recorded. Try again on or after the bill date.")
	case errors.Is(err, repository.ErrPayPeriodClosed):
		fail(http.StatusConflict, "Your books are closed for today's date, so the payment can't be recorded. Reopen the period first.")
	case errors.Is(err, repository.ErrPayablesAccount):
		fail(http.StatusConflict, "Your books can't take this payment: account 2100, Accounts payable, is archived. Ask your accountant, then record it again.")
	case errors.Is(err, repository.ErrPayKeyUsed):
		// Never ask to enter it again: the first one was recorded.
		h.page(w, r, http.StatusConflict, "This form already recorded a different payment. Look at what is still owed below before you enter another.", nil)
	case errors.Is(err, repository.ErrPOKey):
		fail(http.StatusBadRequest, "This form expired. Check the payment and record it again.")
	case err != nil:
		log.Println("❌ Payables pay:", err)
		fail(http.StatusInternalServerError, "The payment could not be saved. Please try again.")
	case res.Duplicate:
		http.Redirect(w, r, PayablesPath+"?done=paidDup", http.StatusSeeOther)
	default:
		http.Redirect(w, r, PayablesPath+"?done=paid", http.StatusSeeOther)
	}
}

// credit records a supplier's credit against one bill.
func (h *PayablesHandler) credit(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	bill, _ := strconv.ParseInt(r.PostFormValue("bill"), 10, 64)
	typed := &payablesTyped{bill: bill, key: poFormKey(r), credit: render.CreditForm{
		Amount: r.PostFormValue("amount"), Tax: strings.TrimSpace(r.PostFormValue("tax")), Reason: r.PostFormValue("reason"),
		Number: r.PostFormValue("number"), Note: r.PostFormValue("note")}}
	fail := func(code int, msg string) { h.page(w, r, code, msg, typed) }
	taxName := businessTax(r).Inline()
	cents, ok := poParseCents(typed.credit.Amount)
	if !ok || cents <= 0 {
		fail(http.StatusBadRequest, "Enter the credit's total, such as 20.00.")
		return
	}
	in := repository.SupplierCreditInput{BillID: bill, Cents: cents, Reason: typed.credit.Reason, Number: typed.credit.Number,
		Note: typed.credit.Note, Key: typed.key}
	if typed.credit.Tax != "" {
		tax, ok := poParseCents(typed.credit.Tax)
		if !ok {
			fail(http.StatusBadRequest, fmt.Sprintf("Enter the %s in the credit, such as 3.00, or 0 if it has none.", taxName))
			return
		}
		in.TaxCents = &tax
	}
	res, err := repository.RecordSupplierCredit(r.Context(), h.Pool, workspaceID(r), in, acct.User)
	switch {
	case errors.Is(err, repository.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, repository.ErrNotManager):
		http.Error(w, payablesForbidden, http.StatusForbidden)
	case errors.Is(err, repository.ErrCreditAmount):
		fail(http.StatusBadRequest, "Enter the credit's total, such as 20.00.")
	case errors.Is(err, repository.ErrCreditReason):
		fail(http.StatusBadRequest, "Choose why the supplier gave the credit.")
	case errors.Is(err, repository.ErrCreditNumber):
		fail(http.StatusBadRequest, "Enter the number on the supplier's credit note.")
	case errors.Is(err, repository.ErrCreditText):
		fail(http.StatusBadRequest, "The credit note number or the note is too long. Keep the number under 80 characters and the note under 200.")
	case errors.Is(err, repository.ErrCreditTaxMissing):
		fail(http.StatusBadRequest, fmt.Sprintf("Enter the %s in the credit. You claimed it back on this bill, so the books need to give that part back. Enter 0 if the credit note shows none.", taxName))
	case errors.Is(err, repository.ErrCreditTaxAmount):
		fail(http.StatusBadRequest, fmt.Sprintf("The %s in a credit can't be more than the credit, or more than you claimed back on this bill, so nothing was recorded.", taxName))
	case errors.Is(err, repository.ErrCreditOverOwed):
		fail(http.StatusConflict, "That credit is more than is still owed on the bill, so nothing was recorded.")
	case errors.Is(err, repository.ErrCreditAccount):
		fail(http.StatusConflict, "Your books can't take this credit: account 5200, Purchase discounts, is archived or used for something else. Ask your accountant, then record the credit again.")
	case errors.Is(err, repository.ErrPayablesAccount):
		fail(http.StatusConflict, "Your books can't take this credit: account 2100, Accounts payable, or 1205, Tax recoverable on purchases, is archived. Ask your accountant, then record the credit again.")
	case errors.Is(err, repository.ErrBeforeBill):
		fail(http.StatusConflict, "A selected bill is dated after today. Nothing was recorded. Try again on or after the bill date.")
	case errors.Is(err, repository.ErrPayPeriodClosed):
		fail(http.StatusConflict, "Your books are closed for today's date, so the credit can't be recorded. Reopen the period first.")
	case errors.Is(err, repository.ErrCreditKeyUsed):
		h.page(w, r, http.StatusConflict, "This form already recorded a different credit. Look at what is still owed below before you enter another.", nil)
	case errors.Is(err, repository.ErrPOKey):
		fail(http.StatusBadRequest, "This form expired. Check the credit and record it again.")
	case err != nil:
		log.Println("❌ Payables credit:", err)
		fail(http.StatusInternalServerError, "The credit could not be saved. Please try again.")
	case res.Duplicate:
		http.Redirect(w, r, PayablesPath+"?done=creditedDup", http.StatusSeeOther)
	default:
		http.Redirect(w, r, PayablesPath+"?done=credited", http.StatusSeeOther)
	}
}

// statement shows one supplier's account between two dates, by default the
// last 90 days.
func (h *PayablesHandler) statement(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	today, status := h.today(r), http.StatusOK
	to, badTo := h.dateFrom(r, "to", today, today)
	from, badFrom := h.dateFrom(r, "from", to.AddDate(0, 0, -89), today)
	msg := cmp.Or(badTo, badFrom)
	if msg == "" && from.After(to) {
		msg = "The end date is before the start date."
	}
	if msg != "" {
		status, to, from = http.StatusBadRequest, today, today.AddDate(0, 0, -89)
	}
	st, err := repository.SupplierStatement(r.Context(), h.Pool, workspaceID(r), id, from, to)
	if errors.Is(err, repository.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		log.Println("❌ Supplier statement:", err)
		http.Error(w, "The statement could not be loaded. Please try again.", http.StatusInternalServerError)
		return
	}
	cur := businessCurrency(r)
	v := &render.SupplierStatementView{SupplierID: id, Supplier: st.Supplier.Name, Archived: st.Supplier.Archived,
		From: from.Format(time.DateOnly), To: to.Format(time.DateOnly), FromLabel: from.Format("Jan 2, 2006"), ToLabel: to.Format("Jan 2, 2006"),
		Opening: signedAmount(cur, st.Opening), Closing: signedAmount(cur, st.Closing),
		Billed: signedAmount(cur, st.Billed), Paid: signedAmount(cur, st.Paid), Credited: signedAmount(cur, st.Credited)}
	if st.Reversed != 0 {
		v.Reversed = signedAmount(cur, st.Reversed)
	}
	for _, l := range st.Lines {
		row := render.SupplierStatementLine{Date: l.Date.Format("Jan 2, 2006"), Balance: signedAmount(cur, l.Balance)}
		row.What, row.Detail = supplierLineText(l)
		if l.Cents >= 0 {
			row.Added = signedAmount(cur, l.Cents)
		} else {
			row.Taken = signedAmount(cur, -l.Cents)
		}
		v.Lines = append(v.Lines, row)
	}
	h.render(w, r, status, "supplier_statement", "Statement: "+st.Supplier.Name, render.PayablesView{Error: msg, Today: today.Format(time.DateOnly), Statement: v})
}

// supplierLineText says what a statement line is, and the bills or note
// that go with it.
func supplierLineText(l repository.SupplierStatementLine) (what, detail string) {
	bills := strings.Join(l.Bills, ", ")
	switch l.Kind {
	case repository.SupplierLineBill:
		return "Bill, " + bills, ""
	case repository.SupplierLinePayment:
		if l.Detail != "" {
			return "Payment from " + l.Detail, "For " + bills
		}
		return "Payment", "For " + bills
	case repository.SupplierLineCredit:
		note, ok := strings.CutPrefix(l.Detail, "Vendor credit: ")
		if !ok {
			return "Credit from the supplier", "For " + bills
		}
		return "Credit from the supplier: " + note, "For " + bills
	}
	return "Payment reversed", "For " + bills
}
