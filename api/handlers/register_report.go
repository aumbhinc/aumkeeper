package handlers

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/posreport"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
	"aumkeeper/internal/sheetimport"
)

const (
	registerReportPath = "/register-report"
	// MaxRegisterReportBytes is the largest report file taken.
	MaxRegisterReportBytes = 3 << 20

	registerRowsShown = 10  // of a list, before "Show all"
	registerRowsMost  = 100 // of a list, on the page at all
)

// RegisterReportHandler reads the sales report of another company's register
// and shows what it means (#1677):
//
//	GET  /register-report                   the upload form
//	POST /register-report                   the result, on the same response
//	GET  /register-report/sample.csv        a report with made-up products
//	POST /register-report/keep              keeps a report the owner has seen
//	GET  /register-report/kept              the kept reports
//	GET  /register-report/kept/{id}         one of them
//	POST /register-report/kept/{id}/remove  undoes keeping it
//	GET  /register-report/summary           what the kept reports say of 7 or 30 days
//
// Owners and admins only: it shows costs and profit. Reading a file saves
// nothing: not the file, not its rows, and nothing of either goes to the
// log. When the columns must be chosen by hand, or the report is to be kept,
// the owner picks the file again, so that the page never carries it either.
type RegisterReportHandler struct {
	Renderer *render.Renderer
	Products *services.ProductService // nil when no database is configured
	Ledger   *services.LedgerService
	Location *time.Location

	// Kept stores reports and Reports has AumKeeper's own sales. Without
	// them the page only reads.
	Kept    *repository.PosImports
	Reports *services.ReportService

	// read is posreport.Read; tests replace it, and now.
	read func([]byte, posreport.Options) (posreport.Report, error)
	now  func() time.Time
}

func NewRegisterReportHandler(r *render.Renderer, products *services.ProductService, ledger *services.LedgerService, loc *time.Location) *RegisterReportHandler {
	return &RegisterReportHandler{Renderer: r, Products: products, Ledger: ledger, Location: loc, read: posreport.Read, now: time.Now}
}

// WithKeeping lets owners keep reports.
func (h *RegisterReportHandler) WithKeeping(kept *repository.PosImports, reports *services.ReportService) *RegisterReportHandler {
	h.Kept, h.Reports = kept, reports
	return h
}

// registerSampleCSV is a week from a made-up shop. The third product loses
// money and the last has no cost, so the sample shows what the page finds.
const registerSampleCSV = "Date,Barcode,Product,Category,Quantity,Net sales,Tax,Total cost\r\n" +
	"2026-11-02,400000000015,Sample sparkling water,Drinks,24,48.00,3.84,21.60\r\n" +
	"2026-11-02,400000000022,Sample oat bar,Snacks,30,52.50,4.20,30.00\r\n" +
	"2026-11-03,400000000039,Sample iced tea,Drinks,12,18.00,1.44,20.40\r\n" +
	"2026-11-04,400000000046,Sample notebook,Stationery,6,27.00,2.16,25.20\r\n" +
	"2026-11-05,400000000015,Sample sparkling water,Drinks,18,36.00,2.88,16.20\r\n" +
	"2026-11-06,400000000022,Sample oat bar,Snacks,-1,-1.75,-0.14,-1.00\r\n" +
	"2026-11-07,400000000053,Sample tote bag,Gifts,3,36.00,2.88,\r\n"

func (h *RegisterReportHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	// The same people, and the same refusal, as the other reports.
	if acct, ok := AccountFrom(r.Context()); ok && !acct.CanManageTeam() {
		http.Error(w, "Only an owner or administrator can see reports.", http.StatusForbidden)
		return
	}
	read := r.Method == http.MethodGet || r.Method == http.MethodHead
	switch {
	case r.URL.Path == registerReportPath+"/sample.csv" && read:
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="aumkeeper-register-report-sample.csv"`)
		io.WriteString(w, registerSampleCSV)
	case r.URL.Path == registerReportPath && read:
		h.show(w, r, http.StatusOK, render.RegisterReportView{Unavailable: h.Products == nil})
	case r.URL.Path == registerReportPath && r.Method == http.MethodPost:
		h.analyze(w, r, false)
	case h.Kept != nil && strings.HasPrefix(r.URL.Path, registerReportPath+"/") && h.kept(w, r, read):
	case r.URL.Path != registerReportPath && read:
		http.NotFound(w, r)
	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	}
}

func (h *RegisterReportHandler) show(w http.ResponseWriter, r *http.Request, status int, v render.RegisterReportView) {
	v.MaxSize = fmt.Sprintf("%d MB", MaxRegisterReportBytes>>20)
	v.CanKeep = h.Kept != nil
	h.Renderer.RenderStatus(w, status, "register_report", &render.RenderData{
		Title: "Register report", Description: "What another register's sales report means",
		Page: "executive", Account: accountFor(r), RegisterReport: v,
	})
}

// analyze shows what an uploaded report means. With keep it also saves it,
// when it is the report the owner was shown.
func (h *RegisterReportHandler) analyze(w http.ResponseWriter, r *http.Request, keep bool) {
	if h.Products == nil || h.Ledger == nil {
		h.show(w, r, http.StatusServiceUnavailable, render.RegisterReportView{Unavailable: true})
		return
	}
	const most = MaxRegisterReportBytes + 64<<10
	tooLarge := render.RegisterReportView{Problem: fmt.Sprintf(
		"That file is larger than %d MB. Export fewer days, or a report with one row for each product.", MaxRegisterReportBytes>>20)}
	if r.ContentLength > most {
		h.show(w, r, http.StatusRequestEntityTooLarge, tooLarge)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, most)
	// The limit is above the largest body, so no part of the file is ever
	// written to a temporary file.
	if err := r.ParseMultipartForm(most); err != nil {
		var large *http.MaxBytesError
		if errors.As(err, &large) {
			h.show(w, r, http.StatusRequestEntityTooLarge, tooLarge)
			return
		}
		h.show(w, r, http.StatusBadRequest, render.RegisterReportView{Problem: "Choose a file to read."})
		return
	}
	view := render.RegisterReportView{Dates: r.PostFormValue("dates"), Sheet: strings.TrimSpace(r.PostFormValue("sheet"))}
	f, head, err := r.FormFile("file")
	if err != nil {
		view.Problem = "Choose a file to read."
		h.show(w, r, http.StatusBadRequest, view)
		return
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, MaxRegisterReportBytes+1))
	switch {
	case err != nil || len(data) == 0:
		view.Problem = "That file is empty. Choose another one."
		h.show(w, r, http.StatusBadRequest, view)
		return
	case len(data) > MaxRegisterReportBytes:
		h.show(w, r, http.StatusRequestEntityTooLarge, tooLarge)
		return
	}

	cur := businessCurrency(r)
	opt := posreport.Options{
		Columns: chosenColumns(r), Sheet: view.Sheet,
		Exponent: cur.Decimals, Location: config.BusinessLocation(r.Context(), h.Location),
	}
	if view.Dates == "day" || view.Dates == "month" {
		dayFirst := view.Dates == "day"
		opt.DayFirst = &dayFirst
	} else {
		view.Dates = ""
	}
	report, err := h.read(data, opt)
	if err != nil {
		var need *posreport.NeedColumns
		if errors.As(err, &need) && len(need.Headers) > 0 {
			view.Choose = columnForm(need, opt.Columns)
			h.show(w, r, http.StatusOK, view)
			return
		}
		view.Problem = registerFileProblem(err)
		h.show(w, r, http.StatusBadRequest, view)
		return
	}

	result, err := h.workOut(r.Context(), workspaceID(r), report, cur)
	if err != nil {
		view.Problem = "Your products could not be read right now, so nothing was worked out. Please try again."
		h.show(w, r, http.StatusInternalServerError, view)
		return
	}
	view.Result = registerResult(result, report, cur)
	status := http.StatusOK
	if h.Kept != nil && !view.Result.Empty {
		var id int64
		if view.Keep, id, status = h.keep(r, report, head.Filename, cur, keep); id > 0 {
			http.Redirect(w, r, fmt.Sprintf("%s/%d?done=kept", registerKeptPath, id), http.StatusSeeOther)
			return
		}
	}
	h.show(w, r, status, view)
}

// workOut compares a report with the business's catalog and expenses as they
// are now.
func (h *RegisterReportHandler) workOut(ctx context.Context, ws int, report posreport.Report, cur currency.Currency) (posreport.Result, error) {
	in := posreport.Input{Report: report}
	var err error
	if in.Items, err = h.items(ctx, ws, cur.Decimals); err != nil {
		log.Println("❌ Register report, products:", err)
		return posreport.Result{}, err
	}
	if !report.From.IsZero() && !report.To.Before(report.From) {
		in.Expenses, err = h.expenses(ctx, ws, report.From, report.To, cur.Decimals)
		if err != nil && !errors.Is(err, services.ErrReportRange) {
			log.Println("❌ Register report, expenses:", err)
		}
	}
	return posreport.Analyze(in), nil
}

// items is the business's catalog as the analysis needs it. As everywhere in
// AumKeeper, a cost or price of 0 is one that was never entered.
func (h *RegisterReportHandler) items(ctx context.Context, ws, exponent int) ([]posreport.Item, error) {
	products, err := h.Products.ListProducts(ctx, ws)
	if err != nil {
		return nil, err
	}
	known := func(v float64) *int64 {
		if c := posreport.MinorUnits(v, exponent); c > 0 {
			return &c
		}
		return nil
	}
	items := make([]posreport.Item, 0, len(products))
	for _, p := range products {
		it := posreport.Item{
			ID: p.ID, Name: p.Name, Archived: p.Status == domain.ProductStatusArchived,
			CostCents: known(p.Cost), PriceCents: known(p.Price),
			Stock: posreport.StockCounted, OnHand: int64(p.StockQuantity),
		}
		switch {
		case p.MadeToOrder:
			// A dish is cooked when it's ordered: it has no shelf to count.
			it.Stock = posreport.StockNotTracked
		case p.NotCounted:
			it.Stock = posreport.StockNeverCounted
		}
		codes := func(sku string, barcodes []string, units int) {
			if sku != "" {
				it.Codes = append(it.Codes, posreport.ItemCode{Value: sku, Units: int64(units), SKU: true})
			}
			for _, b := range barcodes {
				it.Codes = append(it.Codes, posreport.ItemCode{Value: b, Units: int64(units)})
			}
		}
		codes(p.SKU, p.Barcodes, 1)
		for _, pk := range p.Packs {
			codes(pk.SKU, pk.Barcodes, pk.Units)
		}
		items = append(items, it)
	}
	return items, nil
}

// expenses totals the ledger's expenses for the days, pay runs included, by
// category. Refunds of AumKeeper's own sales are left out: those sales
// aren't in the report. The result is empty, not nil, when there are none.
func (h *RegisterReportHandler) expenses(ctx context.Context, ws int, from, to time.Time, exponent int) ([]posreport.Expense, error) {
	day := func(t time.Time) time.Time { return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC) }
	ledger, err := h.Ledger.Ledger(ctx, ws, day(from), day(to))
	if err != nil {
		return nil, err
	}
	hundredths := map[string]int64{}
	for _, e := range ledger.Entries {
		if e.Kind == domain.LedgerExpense && !e.FromInvoice() {
			hundredths[e.Category] += int64(math.Round(e.Amount * 100))
		}
	}
	out := []posreport.Expense{}
	for c, v := range hundredths {
		out = append(out, posreport.Expense{Category: c, Cents: posreport.MinorUnits(float64(v)/100, exponent)})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Cents != out[j].Cents {
			return out[i].Cents > out[j].Cents
		}
		return out[i].Category < out[j].Category
	})
	return out, nil
}

// registerFileProblem says why a file could not be read. Only the reader's
// own sentences are shown; any other error may quote the file.
func registerFileProblem(err error) string {
	if errors.Is(err, sheetimport.ErrUnreadable) {
		msg := err.Error()
		if i := strings.Index(msg, sheetimport.ErrUnreadable.Error()+": "); i >= 0 {
			msg = msg[i+len(sheetimport.ErrUnreadable.Error())+2:]
		}
		return "The file could not be read: " + strings.TrimSuffix(msg, ".") + "."
	}
	var need *posreport.NeedColumns
	switch {
	case errors.As(err, &need):
		return need.Message
	case errors.Is(err, posreport.ErrNoSheet):
		return "The file has no sheet with that name. Check the name, or leave it empty."
	}
	return "The file could not be read as a sales report. Export it again as CSV or Excel (.xlsx), with one heading row above the sales."
}

// ---------------------------------------------------------------------------
// Choosing columns

// registerFields are the columns an owner can point out, in form order.
var registerFields = []struct {
	Field posreport.Field
	Name  string
	Label string
}{
	{posreport.FieldName, "name", "Product name"},
	{posreport.FieldCode, "code", "Barcode or product number"},
	{posreport.FieldQty, "quantity", "Quantity sold"},
	{posreport.FieldNet, "net", "Sales after discounts, before tax"},
	{posreport.FieldGross, "gross", "Sales before discounts"},
	{posreport.FieldDiscount, "discount", "Discount"},
	{posreport.FieldTax, "tax", "Tax"},
	{posreport.FieldTotal, "total", "Total with tax"},
	{posreport.FieldPrice, "price", "Price of one"},
	{posreport.FieldCost, "cost", "Cost of the whole row"},
	{posreport.FieldUnitCost, "unitcost", "Cost of one"},
	{posreport.FieldCategory, "category", "Category or department"},
	{posreport.FieldDate, "date", "Date"},
	{posreport.FieldReceipt, "receipt", "Receipt number"},
	{posreport.FieldType, "type", "Sale or refund"},
}

func registerFieldLabel(f posreport.Field) string {
	for _, rf := range registerFields {
		if rf.Field == f {
			return rf.Label
		}
	}
	return string(f)
}

// noColumn is the answer that the file has no such column.
const noColumn = -1

// chosenColumns reads the dropdowns. nil when none was answered.
func chosenColumns(r *http.Request) map[posreport.Field]int {
	var out map[posreport.Field]int
	for _, rf := range registerFields {
		i, err := strconv.Atoi(r.PostFormValue("col-" + rf.Name))
		if err != nil || i < noColumn || i >= maxColumnChoices {
			continue
		}
		if out == nil {
			out = map[posreport.Field]int{}
		}
		out[rf.Field] = i
	}
	return out
}

// maxColumnChoices is as many columns as the reader reads of a file.
const maxColumnChoices = 200

// columnForm lists the file's columns for each field, starting from the
// owner's last answer or else the reader's guess.
func columnForm(need *posreport.NeedColumns, chosen map[posreport.Field]int) *render.RegisterColumns {
	wanted := map[posreport.Problem]posreport.Field{posreport.NoSales: posreport.FieldNet, posreport.NoProduct: posreport.FieldName}[need.Problem]
	picked := map[posreport.Field]int{}
	for _, c := range need.Guess {
		picked[c.Field] = c.Index
	}
	for f, i := range chosen {
		picked[f] = i
	}
	headers := need.Headers[:min(len(need.Headers), maxColumnChoices)]
	form := &render.RegisterColumns{Message: need.Message}
	for _, rf := range registerFields {
		field := render.RegisterColumnField{Name: "col-" + rf.Name, Label: rf.Label, Missing: rf.Field == wanted}
		at, ok := picked[rf.Field]
		add := func(i int, label string) {
			field.Options = append(field.Options, render.RegisterColumnOption{Value: strconv.Itoa(i), Label: label, Selected: ok && at == i})
		}
		for i, header := range headers {
			if header = strings.TrimSpace(header); header == "" {
				header = fmt.Sprintf("Column %d", i+1)
			}
			add(i, header)
		}
		add(noColumn, "Not in the file")
		form.Fields = append(form.Fields, field)
	}
	return form
}

// ---------------------------------------------------------------------------
// Words

// registerWords writes a result's figures for one business.
type registerWords struct {
	cur currency.Currency
	// scale turns the report's units into the hundredths Currency takes.
	scale int64
}

func (t registerWords) money(cents int64) string { return signedAmount(t.cur, cents*t.scale) }

// percent writes hundredths of a percent with at most one decimal, rounded
// down, so 9.99% never reads as 10%.
func (t registerWords) percent(bp int64) string {
	tenths := bp / 10
	if bp < 0 && bp%10 != 0 {
		tenths--
	}
	sign := ""
	if tenths < 0 {
		sign, tenths = "−", -tenths
	}
	if tenths%10 == 0 {
		return fmt.Sprintf("%s%d%%", sign, tenths/10)
	}
	return fmt.Sprintf("%s%d.%d%%", sign, tenths/10, tenths%10)
}

func (t registerWords) quantity(milli int64) string {
	s := strconv.FormatFloat(float64(milli)/1000, 'f', -1, 64)
	return strings.Replace(s, "-", "−", 1)
}

// costWords names a product's cost and where it comes from.
func (t registerWords) costWords(p posreport.Product) string {
	if p.TodaysCost {
		return "cost " + t.money(p.CostCents) + " at today's cost in AumKeeper"
	}
	return "cost " + t.money(p.CostCents)
}

func (t registerWords) sold(p posreport.Product) string {
	if p.QtyMilli == 0 {
		return "sales " + t.money(p.NetCents)
	}
	return t.quantity(p.QtyMilli) + " sold · sales " + t.money(p.NetCents)
}

func registerProductURL(p posreport.Product, anchor string) string {
	if p.ItemID == 0 {
		return ""
	}
	return "/products/" + strconv.Itoa(p.ItemID) + anchor
}

func newRegisterWords(cur currency.Currency) registerWords {
	t := registerWords{cur: cur, scale: 1}
	for i := cur.Decimals; i < 2; i++ {
		t.scale *= 10
	}
	return t
}

func registerResult(a posreport.Result, rep posreport.Report, cur currency.Currency) *render.RegisterResult {
	t := newRegisterWords(cur)
	v := &render.RegisterResult{Empty: a.Rows == 0, Period: "The file doesn't say which days it covers"}
	if !a.From.IsZero() {
		v.Period = registerPeriod(a.From, a.To)
		if !a.PeriodKnown {
			v.Period += ", with days missing"
		}
	}
	v.Read = plural(a.Rows, "row") + " counted. " + map[posreport.Kind]string{
		posreport.ItemSales:    "Each row is a product's sales.",
		posreport.Transactions: "Each row is a product on a receipt.",
		posreport.DailyTotals:  "Each row is a day's total, without products.",
	}[a.Kind]

	if n := len(rep.Skipped); n > 0 {
		v.Read += " " + plural(n, "row") + " left out, listed below."
	}

	t.readNotes(v, a, rep)
	if v.Empty {
		return v
	}
	v.Figures = t.figures(a)
	v.Warnings = append(t.warnings(a), rep.Cautions...)
	for _, s := range a.Suggestions {
		v.Suggestions = append(v.Suggestions, t.suggestion(s))
	}
	v.Sections = t.sections(a)
	return v
}

func (t registerWords) figures(a posreport.Result) []render.RegisterFigure {
	sales := render.RegisterFigure{Key: "sales", Label: "Sales", Value: t.money(a.SalesCents), Sub: "After discounts, before tax"}
	if a.SalesIncludeTax {
		sales.Label, sales.Sub = "Sales with tax", "The file has no sales without tax"
	}
	switch {
	case a.BeforeDiscounts && a.TaxUnclear:
		sales.Sub = "Before any discounts. The file doesn't say if tax is in it"
	case a.BeforeDiscounts:
		sales.Sub = "Before any discounts and tax"
	case a.TaxUnclear:
		sales.Sub = "After discounts. The file doesn't say if tax is in it"
	}
	if a.RefundCents > 0 {
		sales.Sub += ". Refunds of " + t.money(a.RefundCents) + " are taken off"
	}

	cost := render.RegisterFigure{Key: "cost", Label: "Cost of what was sold", Value: "Not known", Sub: "Neither the file nor your products have a cost"}
	if a.NoQuantityRows > 0 {
		cost.Sub = "The file has no quantities to work it out with"
	}
	if a.CostRows > 0 {
		cost.Value = t.money(a.CostCents)
		cost.Sub = "Known for all of these sales"
		if !a.CostComplete {
			cost.Sub = "Known for " + t.coverage(a) + " of sales"
		}
		if a.TodaysCostRows > 0 {
			cost.Sub += ". Today's cost in AumKeeper is used for " + plural(a.TodaysCostRows, "row") + ", and it may differ from the cost then"
		}
	}

	gross := render.RegisterFigure{Key: "gross", Label: "Gross profit", Value: "Not known", Sub: "It needs the cost of what was sold"}
	switch {
	case a.SalesIncludeTax:
		gross.Sub = "Sales include tax you pass on, so profit would look too high. Export a report with a tax column"
	case a.GrossKnown:
		gross.Value, gross.Tone = t.money(a.GrossCents), toneIf(a.GrossCents < 0, "red")
		gross.Sub = "Sales less the cost of the goods"
		if a.MarginOK {
			gross.Sub = "A margin of " + t.percent(a.MarginBP)
		}
		if !a.CostComplete {
			gross.Label = "Gross profit on " + t.coverage(a) + " of sales"
			gross.Sub += ", only on the sales whose cost is known. The other " + t.money(a.SalesCents-a.CoveredCents) + " is not in it"
		}
	}

	net := render.RegisterFigure{Key: "net", Label: "Estimated net profit", Value: "Not estimated"}
	switch a.Held {
	case posreport.NetShown:
		net.Value, net.Tone = t.money(a.NetCents), toneIf(a.NetCents < 0, "red")
		net.Sub = "Gross profit less " + t.money(a.ExpenseCents) + " of expenses dated on these days in AumKeeper. Bills you haven't recorded, or that fall on other days, would change it"
	case posreport.HeldTax:
		net.Sub = "Sales include tax, so it would look too high"
	case posreport.HeldCosts:
		net.Sub = "Some costs are missing, so it would be wrong"
	case posreport.HeldUnsure:
		net.Sub = "The file leaves something open, as said below, so it could look too high"
	case posreport.HeldPeriod:
		net.Sub = "The days of some sales aren't known, so expenses can't be matched to them"
	case posreport.HeldNotRead:
		net.Sub = "Your expenses for these days couldn't be compared. A report can cover up to a year"
	case posreport.HeldNoneRecorded:
		net.Sub = "No rent, wages or other costs are recorded for these days, so it would look too high"
	}
	return []render.RegisterFigure{sales, cost, gross, net}
}

// coverage is the share of sales with a known cost.
func (t registerWords) coverage(a posreport.Result) string {
	switch {
	case !a.CostComplete && a.CoverageBP >= 9_990:
		return "almost all"
	case a.CoverageBP < 10:
		return "almost none"
	}
	return t.percent(a.CoverageBP)
}

func (t registerWords) warnings(a posreport.Result) []string {
	var out []string
	if a.StatedCents != nil && a.DifferenceCents != 0 {
		out = append(out, fmt.Sprintf("The report's own total is %s, but its rows add up to %s. That is a difference of %s. The figures here use the rows.",
			t.money(*a.StatedCents), t.money(a.SalesCents), t.money(max(a.DifferenceCents, -a.DifferenceCents))))
	}
	if a.NoQuantityRows > 0 {
		out = append(out, plural(a.NoQuantityRows, "row")+" without a quantity: AumKeeper knows what one costs, but not how many were sold. Export a report with a quantity column to see their profit.")
	}
	return out
}

func (t registerWords) suggestion(s posreport.Suggestion) render.RegisterSuggestion {
	p := s.Product
	out := render.RegisterSuggestion{Link: s.Link, Money: t.money(s.Cents) + " of sales"}
	if s.Action == posreport.ActStock {
		out.Money += " over the count"
	}
	// many words a group: "Coffee", or "4 products, starting with Coffee".
	many := p.Name
	if s.Count > 1 {
		many = fmt.Sprintf("%d products, starting with %s", s.Count, p.Name)
	}
	open := func() string {
		if p.ItemID == 0 {
			return "Work out a price"
		}
		return "Open the product"
	}
	switch s.Action {
	case posreport.ActLoss:
		profit, _ := p.ProfitCents()
		out.Title = "Look at the price of " + p.Name
		out.Why = fmt.Sprintf("It brought in %s and %s, so it lost %s.", t.money(p.NetCents), t.costWords(p), t.money(-profit))
		if each, ok := p.PerUnit(p.NetCents); ok {
			if cost, ok := p.PerUnit(p.CostCents); ok {
				out.Why += fmt.Sprintf(" One sold for about %s and costs about %s.", t.money(each), t.money(cost))
			}
		}
		if p.PriceCents != nil {
			out.Why += " Its price in AumKeeper is " + t.money(*p.PriceCents) + "."
		}
		out.Why += " Consider a higher price or a cheaper supplier. A new price goes into your register too."
		out.LinkText = open()
	case posreport.ActThin:
		profit, _ := p.ProfitCents()
		margin, _ := p.MarginBP()
		out.Title = "See if " + p.Name + " can earn more"
		out.Why = fmt.Sprintf("It earned %s on %s of sales, a margin of %s. Under %s leaves little for rent and wages. Consider a small price rise or a cheaper supplier.",
			t.money(profit), t.money(p.NetCents), t.percent(margin), t.percent(posreport.ThinMarginBP))
		out.LinkText = open()
	case posreport.ActCost:
		out.Title = "Add the cost of " + many
		out.Why = "Without a cost, nobody can say whether these sales made money. Add what you pay, then look at these figures again."
		out.LinkText = "Add a cost"
	case posreport.ActAdd:
		out.Title = "Add " + many + " to AumKeeper"
		out.Why = "Your register sold this, but it wasn't found in your products and the file has no cost for it, so its profit isn't known."
		out.LinkText = "Add the product"
		if s.Count > 1 {
			out.Why = "Your register sold these, but they weren't found in your products and the file has no cost for them, so their profit isn't known."
			out.LinkText = "Add products from a spreadsheet"
		}
	case posreport.ActStock:
		out.Title = "Count " + many
		out.Why = fmt.Sprintf("Your register sold %s of %s, and AumKeeper's count today is %d. A delivery that wasn't recorded would explain it, and so would a wrong count. Consider counting the shelf.",
			t.quantity(p.QtyMilli), p.Name, p.OnHand)
		out.LinkText = "Start a count"
	case posreport.ActTotal:
		out.Title = "Find out why the report's total is different"
		out.Why = "The report's own total and its rows don't agree. Consider exporting it again before you rely on these figures."
		out.Money, out.LinkText = t.money(s.Cents)+" difference", "Read another report"
	case posreport.ActItems:
		out.Title = "Ask your register for a report by product"
		out.Why = "This one has only totals. A report with a row for each product shows which ones earn and which ones lose money."
		out.LinkText = "Read another report"
	case posreport.ActExpenses:
		out.Title = "Record your rent, wages and other costs"
		out.Why = "None are recorded for these days, so net profit can't be estimated. Consider adding what you paid."
		out.Money, out.LinkText = "", "Open the ledger"
	}
	return out
}

func (t registerWords) sections(a posreport.Result) []render.RegisterSection {
	var out []render.RegisterSection
	products := func(id, title, intro string, ps []posreport.Product, row func(posreport.Product) render.RegisterRow) {
		if len(ps) == 0 {
			return
		}
		var rows []render.RegisterRow
		for _, p := range ps[:min(len(ps), registerRowsMost)] {
			r := row(p)
			r.Name = p.Name
			rows = append(rows, r)
		}
		out = append(out, registerList(id, title, intro, rows, len(ps)))
	}
	losing := "These cost more than they brought in."
	if a.SalesIncludeTax {
		losing += " Sales include tax here, so the real loss is larger."
	}
	products("losing", "Products losing money", losing, a.Losing, func(p posreport.Product) render.RegisterRow {
		profit, _ := p.ProfitCents()
		return render.RegisterRow{URL: registerProductURL(p, "#pricing"), Sub: t.sold(p) + " · " + t.costWords(p), Amount: t.money(profit), Tag: "loss", Tone: "red"}
	})
	products("thin", "Thin margin", "These keep less than "+t.percent(posreport.ThinMarginBP)+" of their sales after the cost of the goods.", a.Thin, func(p posreport.Product) render.RegisterRow {
		profit, _ := p.ProfitCents()
		margin, _ := p.MarginBP()
		return render.RegisterRow{URL: registerProductURL(p, "#pricing"), Sub: t.sold(p) + " · " + t.costWords(p), Amount: t.percent(margin), Tag: "earned " + t.money(profit)}
	})
	top := a.Products
	if len(top) > registerRowsShown {
		top = top[:registerRowsShown]
	}
	products("top", "Top sellers", "By sales.", top, func(p posreport.Product) render.RegisterRow {
		row := render.RegisterRow{URL: registerProductURL(p, ""), Amount: t.money(p.NetCents), Tag: "cost missing"}
		if p.QtyMilli != 0 {
			row.Sub = t.quantity(p.QtyMilli) + " sold"
		}
		if margin, ok := p.MarginBP(); ok && !a.SalesIncludeTax {
			row.Tag = t.percent(margin) + " margin"
		} else if p.CostKnown {
			row.Tag = ""
		}
		return row
	})
	products("no-cost", "Products with no cost", "In your products, but without what you pay for them. A cost of 0 counts as not entered.", a.NoCost, func(p posreport.Product) render.RegisterRow {
		return render.RegisterRow{URL: registerProductURL(p, "#cost"), Sub: "Add its cost", Amount: t.money(p.NetCents)}
	})
	missing := "Your register sold these, and none of your products is surely the same by barcode, SKU or name."
	if a.CatalogEmpty {
		missing = "You have no products in AumKeeper yet."
	}
	products("not-in-catalog", "Not in your AumKeeper products", missing, a.NotInCatalog, func(p posreport.Product) render.RegisterRow {
		var sub []string
		if p.Code != "" && p.Code != p.Name {
			sub = append(sub, p.Code)
		}
		if p.QtyMilli != 0 {
			sub = append(sub, t.quantity(p.QtyMilli)+" sold")
		}
		return render.RegisterRow{Sub: strings.Join(sub, " · "), Amount: t.money(p.NetCents)}
	})
	products("stock", "Stock to check", "The register sold more than AumKeeper counts on the shelf today. Deliveries during these days explain many of these. It is only a hint, and no count was changed.", a.StockHints, func(p posreport.Product) render.RegisterRow {
		return render.RegisterRow{URL: registerProductURL(p, "#stock"), Sub: "AumKeeper's count today is " + strconv.FormatInt(p.OnHand, 10), Amount: t.quantity(p.QtyMilli) + " sold"}
	})

	totals := func(id, title, intro, none string, amounts []posreport.Amount) {
		if len(amounts) == 0 {
			return
		}
		var rows []render.RegisterRow
		for _, x := range amounts[:min(len(amounts), 400)] {
			name := x.Label
			if !x.Day.IsZero() {
				name = x.Day.Format("Mon, Jan 2, 2006")
			}
			if name == "" {
				name = none
			}
			rows = append(rows, render.RegisterRow{Name: name, Amount: t.money(x.Cents)})
		}
		out = append(out, registerList(id, title, intro, rows, len(amounts)))
	}
	totals("categories", "Sales by category", "As the report names them.", "No category", a.Categories)
	totals("days", "Sales by day", "", "No day given", a.Days)

	if len(a.Expenses)+len(a.StockPurchases) > 0 {
		s := render.RegisterSection{ID: "expenses", Title: "Expenses on these days",
			Intro: "From your ledger in AumKeeper, for the whole business."}
		for _, e := range a.Expenses {
			s.Rows = append(s.Rows, render.RegisterRow{Name: e.Category, URL: "/ledger", Amount: t.money(e.Cents)})
		}
		for _, e := range a.StockPurchases {
			s.Rows = append(s.Rows, render.RegisterRow{Name: e.Category, URL: "/ledger", Amount: t.money(e.Cents),
				Sub: "Not taken off net profit: it buys stock, and the cost of what was sold is already counted", Tag: "left out"})
		}
		out = append(out, s)
	}
	return out
}

// registerList shows the first rows and folds the rest away.
func registerList(id, title, intro string, rows []render.RegisterRow, total int) render.RegisterSection {
	s := render.RegisterSection{ID: id, Title: title, Intro: intro, Rows: rows, Hidden: total - len(rows)}
	if len(rows) > registerRowsShown {
		s.Rows, s.Rest = rows[:registerRowsShown], rows[registerRowsShown:]
	}
	return s
}

// readNotes says how the file was understood.
func (t registerWords) readNotes(v *render.RegisterResult, a posreport.Result, rep posreport.Report) {
	for _, c := range rep.Columns {
		v.Columns = append(v.Columns, fmt.Sprintf("“%s” is read as: %s", c.Header, strings.ToLower(registerFieldLabel(c.Field))))
	}
	v.Ignored = rep.Ignored
	if rep.Sheet != "" {
		v.Notes = append(v.Notes, "The sheet “"+rep.Sheet+"” was read.")
	}
	v.Notes = append(v.Notes, rep.Notes...)
	if n := len(a.Products); n > 0 {
		v.Notes = append(v.Notes, fmt.Sprintf("Products matched to yours: %d by barcode, %d by SKU, %d by name. Not matched: %d.",
			a.Matched[posreport.ByBarcode], a.Matched[posreport.BySKU], a.Matched[posreport.ByName], a.Matched[posreport.Unmatched]))
	}
	if a.StatedCents != nil && a.DifferenceCents == 0 {
		v.Notes = append(v.Notes, "The rows add up to the report's own total.")
	}
	for i, s := range rep.Skipped {
		if i == 20 {
			v.SkippedMore = len(rep.Skipped) - i
			break
		}
		v.Skipped = append(v.Skipped, fmt.Sprintf("Row %d: %s", s.Row, s.Reason))
	}
}
