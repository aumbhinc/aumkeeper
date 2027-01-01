package services

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/config"
	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/sheetimport"
)

// Adding many tasks, customers or orders at once from a pasted list or a
// CSV (#1678). Staff lists came first and have their own rules
// (staff_bulk.go); these three share this file.

// MaxListBytes limits one pasted or uploaded list, spreadsheets included.
const MaxListBytes = 2 << 20

// What a list holds, named after the page it belongs to.
const (
	ListTasks     = "tasks"
	ListCustomers = "customers"
	ListOrders    = "orders"
	ListShifts    = "schedule"
	ListSuppliers = "purchasing"
	ListExpenses  = "ledger"
)

// ListMax is how many lines one list may have.
var ListMax = map[string]int{ListTasks: 1000, ListCustomers: 2000, ListOrders: 500, ListShifts: 1000, ListSuppliers: 1000, ListExpenses: 1000}

// ErrList is a problem with the whole list; its text is for the owner.
var ErrList = errors.New("the list could not be read")

type listError string

func (e listError) Error() string        { return string(e) }
func (e listError) Is(target error) bool { return target == ErrList }

// What happens to one row of the check.
const (
	ListAdd  = "add"
	ListSkip = "skip"
	ListFix  = "fix"
)

// ListRow is one task, customer or order and what adding it would do.
type ListRow struct {
	Line    int
	Name    string
	Details []string
	Outcome string
	Reason  string
	// Notes are details that were left out or changed. They never stop
	// the row being added.
	Notes []string
	// Total is an order's total, tax included, or an expense, in cents.
	Total    int64
	HasTotal bool

	task     domain.Task
	customer domain.Customer
	order    domain.Order
	shift    domain.Shift
	entry    domain.LedgerEntry
	supplier repository.SupplierInput
	ref      string     // an order's number in the list
	dated    bool       // the list says the order's day
	cells    [][]string // the row's lines again, to correct and send back
}

// ListPlan is what adding a list would do. Nothing is saved yet.
type ListPlan struct {
	Rows           []ListRow
	Add, Skip, Fix int
	Headings       bool
	Ignored        []string // columns not used
	Near           []ListNear
	Unclear        []ListUnclear // columns not used, because either could be the one
	// Unread names other parts that were not read, such as a second sheet.
	Unread []string
	// Text is the list to send back. It has only the columns that are used,
	// without numbers that look like a Social Security or card number;
	// Removed is set when one was taken out.
	Text    string
	Removed bool
	// Day is the business day that "today" and "Friday" were read from.
	Day time.Time
	// Week is the Monday that "Tue" on a schedule belongs to.
	Week     time.Time
	Currency currency.Currency
	// Warn is what the owner should look at before adding.
	Warn []string
	// TaxRate is the tax on orders, in percent. TaxInclusive says the prices
	// already include it; otherwise it is added.
	TaxRate      float64
	TaxInclusive bool

	heading []string
}

// ListResult is what adding a list did.
type ListResult struct {
	Added int
	// Already is how many the check meant to add but found there: the same
	// list sent twice, or a task finished since.
	Already int
	// Left holds the rows that still need a fix, and Text their lines.
	Left    []ListRow
	Text    string
	Removed bool
}

// ClosedBooks says through which day the books are closed.
type ClosedBooks interface {
	ClosedThrough(ctx context.Context, workspaceID int) (time.Time, bool, error)
}

// closedNote is why a row dated on d can't be saved, or "".
func (s *ListImportService) closedNote(ctx context.Context, workspaceID int) (func(d time.Time) string, error) {
	if s.Books == nil {
		return func(time.Time) string { return "" }, nil
	}
	through, closed, err := s.Books.ClosedThrough(ctx, workspaceID)
	if err != nil {
		return nil, err
	}
	return func(d time.Time) string {
		if !closed || d.Format(time.DateOnly) > through.Format(time.DateOnly) {
			return ""
		}
		return "The books are closed through " + through.Format("Jan 2, 2006") + ". The owner can reopen them first."
	}, nil
}

// ListImportService reads the lists and saves them.
type ListImportService struct {
	Repo      *repository.ListImportRepository
	Tasks     *TaskService
	Staff     *StaffService
	Customers *CustomerService
	Products  *ProductService
	Orders    *OrderService
	Books     ClosedBooks
	Schedule  *ScheduleService
	Ledger    *LedgerService
	Location  *time.Location
	Now       func() time.Time
}

// ListContext is what a list is read against.
type ListContext struct {
	// Day is the day an earlier check used, so that "tomorrow" still means
	// the same after midnight; zero, or more than a day away, means today.
	Day time.Time
	// Week is any day of the week a schedule is for; zero means this week.
	Week     time.Time
	Currency currency.Currency
	// Leave names columns the owner doesn't want used.
	Leave []string
	// Near is what an earlier check read under another name: the list it
	// sent back has the known names, and the owner is still told.
	Near []ListNear
}

// Today is the business's own day.
func (s *ListImportService) Today(ctx context.Context) time.Time {
	return config.BusinessDate(s.Now(), config.BusinessLocation(ctx, s.Location))
}

// Plan says what adding the list would do. It saves nothing.
func (s *ListImportService) Plan(ctx context.Context, workspaceID int, kind string, src []byte, in ListContext) (ListPlan, error) {
	if workspaceID <= 0 {
		return ListPlan{}, ErrNoWorkspace
	}
	today := s.Today(ctx)
	day := in.Day
	if d := today.Sub(day); d < -24*time.Hour || d > 24*time.Hour {
		day = today
	}
	if kind == ListOrders && looksLikeShopifyOrders(src) {
		return ListPlan{}, listError("This is an order file from Shopify. Import it under Draft orders or Past orders, which keep its dates and prices and leave your stock alone.")
	}
	recs, plan, err := parseList(ctx, kind, src, in.Leave...)
	if err != nil {
		return ListPlan{}, err
	}
	plan.Near = append(stillNear(kind, in, plan), plan.Near...)
	if in.Week.IsZero() {
		in.Week = day
	}
	plan.Day, plan.Currency = day, in.Currency
	plan.Week = in.Week.AddDate(0, 0, -(int(in.Week.Weekday())+6)%7)
	switch kind {
	case ListTasks:
		err = s.planTasks(ctx, workspaceID, &plan, recs)
	case ListCustomers:
		err = s.planCustomers(ctx, workspaceID, &plan, recs)
	case ListShifts:
		err = s.planShifts(ctx, workspaceID, &plan, recs)
	case ListSuppliers:
		err = s.planSuppliers(ctx, workspaceID, &plan, recs)
	case ListExpenses:
		err = s.planExpenses(ctx, workspaceID, &plan, recs)
	default:
		err = s.planOrders(ctx, workspaceID, &plan, recs)
	}
	if err != nil {
		return plan, err
	}
	for i := range plan.Rows {
		switch r := &plan.Rows[i]; r.Outcome {
		case ListAdd:
			plan.Add++
		case ListSkip:
			plan.Skip++
			r.Notes = nil
		default:
			plan.Fix++
			r.Notes = nil
		}
	}
	return plan, nil
}

// Add saves the rows Plan would add. Sending the same list again, even at
// the same moment, adds nothing twice.
func (s *ListImportService) Add(ctx context.Context, workspaceID int, kind string, src []byte, in ListContext, by domain.User) (ListResult, error) {
	plan, err := s.Plan(ctx, workspaceID, kind, src, in)
	res := ListResult{Text: plan.Text, Removed: plan.Removed}
	if err != nil {
		return res, err
	}
	// Suppliers, expenses and orders are each saved on their own. What was
	// saved can be undone, also when a later one fails.
	var ids []int64
	ctx, created := repository.NoteCreated(ctx)
	defer func() {
		if err := s.Repo.Record(context.WithoutCancel(ctx), workspaceID, kind, ids, created, by); err != nil {
			log.Printf("❌ %s list was added but can't be undone as one: %v", kind, err)
		}
	}()
	var tasks []domain.Task
	var customers []domain.Customer
	var shifts []domain.Shift
	for _, r := range plan.Rows {
		switch {
		case r.Outcome == ListFix:
			res.Left = append(res.Left, r)
		case r.Outcome != ListAdd:
		case kind == ListTasks:
			r.task.CreatedBy = by.ID
			tasks = append(tasks, r.task)
		case kind == ListCustomers:
			customers = append(customers, r.customer)
		case kind == ListShifts:
			shifts = append(shifts, r.shift)
		case kind == ListSuppliers:
			id, err := s.Repo.AddSupplier(ctx, workspaceID, r.supplier, by)
			switch {
			case err == nil:
				res.Added++
				ids = append(ids, id)
			case errors.Is(err, repository.ErrSupplierExists):
				res.Already++
			default:
				return res, fmt.Errorf("add supplier list, line %d: %w", r.Line, err)
			}
		case kind == ListExpenses:
			var field *FieldError
			switch e, err := s.Ledger.AddEntry(ctx, r.entry, by.ID); {
			case err == nil:
				res.Added++
				ids = append(ids, int64(e.ID))
			case errors.As(err, &field), errors.Is(err, accounting.ErrPeriodClosed):
				r.Outcome, r.Reason = ListFix, err.Error()
				res.Left = append(res.Left, r)
			default:
				return res, fmt.Errorf("add expense list, line %d: %w", r.Line, err)
			}
		default:
			r.order.CreatedBy = by
			o, err := s.Orders.CreateOrder(ctx, r.order)
			var placed *AlreadyPlacedError
			var field *FieldError
			switch {
			case err == nil:
				res.Added++
				ids = append(ids, int64(o.ID))
			case errors.As(err, &placed):
				res.Already++
			case errors.As(err, &field):
				// Someone sold the last one since the check.
				r.Outcome, r.Reason = ListFix, field.Msg
				res.Left = append(res.Left, r)
			default:
				return res, fmt.Errorf("add order list, line %d: %w", r.Line, err)
			}
		}
	}
	switch kind {
	case ListTasks:
		res.Added, err = s.Repo.AddTasks(ctx, workspaceID, tasks, by)
	case ListCustomers:
		res.Added, err = s.Repo.AddCustomers(ctx, workspaceID, customers, by)
	case ListShifts:
		res.Added, err = s.Repo.AddShifts(ctx, workspaceID, shifts, by)
	}
	if err != nil {
		return res, err
	}
	if saved := len(tasks) + len(customers) + len(shifts); saved > 0 {
		res.Already = saved - res.Added
	}
	var left listWriter
	if len(res.Left) > 0 && plan.heading != nil {
		left.write(0, plan.heading)
	}
	wrote := map[int]bool{} // a line of a schedule can hold several shifts
	for _, r := range res.Left {
		if wrote[r.Line] {
			continue
		}
		wrote[r.Line] = true
		for _, c := range r.cells {
			left.write(0, c)
		}
	}
	res.Text = left.String()
	return res, nil
}

// listHeadings are the column names a spreadsheet's first row may use.
var listHeadings = map[string]map[string]string{
	ListTasks: {
		"task": "title", "tasks": "title", "task name": "title", "title": "title", "to do": "title", "todo": "title", "to-do": "title",
		"description": "description", "notes": "notes", "note": "notes", "details": "notes", "instructions": "notes", "comments": "notes",
		"assigned to": "staff", "assign to": "staff", "assignee": "staff", "staff": "staff", "employee": "staff", "staff name": "staff", "employee name": "staff", "who": "staff",
		"due": "due", "due date": "due", "due on": "due", "deadline": "due", "date": "due",
		"priority": "priority",
		"repeat":   "repeat", "repeats": "repeat", "frequency": "repeat", "how often": "repeat",
	},
	ListCustomers: {
		"name": "name", "full name": "name", "customer": "name", "customer name": "name", "client": "name", "client name": "name", "display name": "name", "contact name": "name",
		"first name": "first", "first": "first", "last name": "last", "last": "last", "surname": "last",
		"company": "company", "company name": "company", "business": "company", "business name": "company", "organization": "company",
		"email": "email", "e-mail": "email", "email address": "email", "e-mail address": "email",
		"phone": "phone", "phone number": "phone", "mobile": "phone", "mobile number": "phone", "cell": "phone", "cell phone": "phone", "telephone": "phone",
		"address": "street", "street": "street", "street address": "street", "address 1": "street", "address line 1": "street", "billing address": "street",
		"city": "city", "town": "city", "state": "state", "province": "state",
		"zip": "zip", "zip code": "zip", "zipcode": "zip", "postal code": "zip", "postcode": "zip",
		"notes": "notes", "note": "notes", "comments": "notes",
	},
	ListOrders: {
		"customer": "customer", "customer name": "customer", "client": "customer", "customer email": "customer", "name": "customer",
		"product": "product", "product name": "product", "product or sku": "product", "item": "product", "item name": "product", "sku": "sku", "product code": "sku", "barcode": "sku", "upc": "sku",
		"quantity": "quantity", "qty": "quantity", "count": "quantity",
		"date": "date", "order date": "date",
		"order": "order", "order number": "order", "order #": "order", "order no": "order", "order id": "order",
		"notes": "notes", "note": "notes", "order notes": "notes",
	},
}

// headingNames are listHeadings by the name NormalizeHeader gives them.
var headingNames = sync.OnceValue(func() map[string]map[string]string {
	out := map[string]map[string]string{}
	for kind, names := range listHeadings {
		out[kind] = map[string]string{}
		for n, col := range names {
			out[kind][sheetimport.NormalizeHeader(n)] = col
		}
	}
	return out
})

// headingRow reads a heading row, or returns nil when rec isn't one. below is
// what is under it, and leave names columns the owner wants left out.
func headingRow(kind string, rec []string, below []sheetimport.Row, leave []string) (cols, ignored []string, near []ListNear, unclear []ListUnclear) {
	cols = make([]string, len(rec))
	for i, h := range rec {
		if kind == ListShifts && h != "" && headingNames()[kind][sheetimport.NormalizeHeader(h)] == "" && dayColumn(h) {
			cols[i] = dayPrefix + h
			continue
		}
		if strings.Contains(h, "@") || len(digits(h)) >= 7 {
			return nil, nil, nil, nil
		}
		cols[i] = headingNames()[kind][sheetimport.NormalizeHeader(h)]
	}
	near, unclear = nearColumns(kind, rec, cols, below)
	for i, h := range rec {
		if cols[i] != "" && slices.Contains(extraColumns[kind], cols[i]) && slices.Contains(leave, h) {
			cols[i] = ""
		}
		if cols[i] == "" && h != "" {
			ignored = append(ignored, h)
		}
	}
	has := func(c string) bool { return slices.Contains(cols, c) }
	switch kind {
	case ListTasks:
		// Without a title column, the description says what to do.
		into := "notes"
		if !has("title") {
			into = "title"
		}
		if i := slices.Index(cols, "description"); i >= 0 && into == "notes" {
			// The description is the notes, so a near name for them is not.
			near = slices.DeleteFunc(near, func(n ListNear) bool {
				if cols[n.at] != "" && n.As != listLabels[kind]["notes"] {
					return false
				}
				if cols[n.at] != "" {
					cols[n.at], ignored = "", append(ignored, rec[n.at])
				}
				return true
			})
			unclear = slices.DeleteFunc(unclear, func(u ListUnclear) bool { return u.As == listLabels[kind]["notes"] })
		}
		for i := range cols {
			if cols[i] == "description" {
				cols[i] = into
			}
		}
		if !has("title") {
			return nil, nil, nil, nil
		}
	case ListCustomers:
		if !has("name") && !has("first") && !has("company") {
			return nil, nil, nil, nil
		}
	case ListShifts:
		grid := slices.ContainsFunc(cols, func(c string) bool { return strings.HasPrefix(c, dayPrefix) })
		if !has("staff") || !grid && !has("times") && !has("start") {
			// A grid often has nothing above the names.
			if days := len(rec) - len(ignored); rec[0] != "" || days < 3 || !grid {
				return nil, nil, nil, nil
			}
			cols[0] = "staff"
		}
	case ListSuppliers:
		if !has("name") {
			return nil, nil, nil, nil
		}
	case ListExpenses:
		if !has("amount") || !has("date") {
			return nil, nil, nil, nil
		}
	default:
		if !has("customer") || !has("product") && !has("sku") {
			return nil, nil, nil, nil
		}
	}
	return cols, ignored, near, unclear
}

// listRec is one line of the list. cols is nil without a heading row.
type listRec struct {
	line  int
	cols  []string
	cells []string
	// allNotes keeps the notes of every column that has them. Orders and
	// expenses are known again by their notes, so there the first is used.
	allNotes bool
}

// get is the first filled cell of a column.
func (r listRec) get(col string) string {
	if col == "notes" && r.allNotes {
		var all []string
		for i, c := range r.cols {
			if c == col && i < len(r.cells) && r.cells[i] != "" && !slices.Contains(all, r.cells[i]) {
				all = append(all, r.cells[i])
			}
		}
		return strings.Join(all, "\n")
	}
	for i, c := range r.cols {
		if c == col && i < len(r.cells) && r.cells[i] != "" {
			return r.cells[i]
		}
	}
	return ""
}

// ListTemplateRow starts the example row of a downloaded template. It is
// never added.
const ListTemplateRow = "EXAMPLE (delete this row)"

// parseList reads a typed or pasted list, a CSV file or an Excel workbook.
func parseList(ctx context.Context, kind string, src []byte, leave ...string) ([]listRec, ListPlan, error) {
	var plan ListPlan
	if len(bytes.TrimSpace(src)) == 0 {
		return nil, plan, listError("The list is empty. Put one on each line.")
	}
	if len(src) > MaxListBytes {
		return nil, plan, listError("The list is too large. Split it and add one part at a time.")
	}
	sheets, err := sheetimport.ReadContext(ctx, src)
	if errors.Is(err, sheetimport.ErrUnreadable) {
		return nil, plan, listError("The list could not be read: " + strings.TrimPrefix(err.Error(), sheetimport.ErrUnreadable.Error()+": ") + ".")
	}
	if err != nil {
		return nil, plan, err
	}
	sheet := sheets[0]
	for _, other := range sheets[1:] {
		plan.Unread = append(plan.Unread, "sheet "+other.Name)
	}
	rows := sheet.Rows

	// The column names are on the first line, or under a title or two.
	var cols, used []string
	unnamed := map[int]bool{} // columns without a name, until one is reported
	rows0 := 1
	for i := range min(len(rows), 5) {
		c, ignored, near, unclear := headingRow(kind, rows[i].Cells, rows[i+1:], leave)
		if c == nil {
			continue
		}
		for _, above := range rows[:i] {
			if len(above.Cells) > 1 && i > 0 && filled(above.Cells) > 1 {
				c = nil // more than a title: it is a line of the list
			}
		}
		if c == nil {
			break
		}
		for _, above := range rows[:i] {
			plan.Unread = append(plan.Unread, fmt.Sprintf("line %d (%s)", above.Line, strings.Join(above.Cells, " ")))
		}
		cols, plan.Ignored, plan.Near, plan.Unclear = c, ignored, near, unclear
		for j, h := range rows[i].Cells {
			unnamed[j] = h == ""
		}
		// A near name is replaced by the known one, so the list reads the same
		// when it is sent back to be added.
		names := slices.Clone(rows[i].Cells)
		for _, n := range near {
			names[n.at] = n.As
		}
		plan.Headings, plan.heading, used = true, usedCells(cols, names), usedCells(cols, cols)
		rows0, rows = rows[i].Line, rows[i+1:]
		break
	}

	var recs []listRec
	var kept listWriter
	if cols != nil {
		kept.write(rows0, plan.heading)
	}
	hidden := 0
	allNotes := kind != ListOrders && kind != ListExpenses
	second := map[int]int{} // lines with a value that an earlier column has
	for _, row := range rows {
		if row.Hidden {
			hidden++
			continue
		}
		rec := row.Cells
		if cols != nil {
			// A stray quotation mark can join two whole lines into one.
			if len(cols) > 1 && row.Joined >= len(cols)-1 {
				return nil, plan, listError(fmt.Sprintf("Line %d has a quotation mark that joins it to the next line. Remove it and check again.", row.Line))
			}
			// Values past the last column name would be lost, and a comma too
			// many moves the ones before them into the wrong column.
			if len(rec) > len(cols) {
				extra := strings.Join(rec[len(cols):], ", ")
				if row.Width > 0 {
					return nil, plan, listError(fmt.Sprintf("Line %d has more values than there are columns (%s). If a value has a comma in it, put quotation marks around it, or choose the Excel file instead.", row.Line, extra))
				}
				plan.Unread = append(plan.Unread, fmt.Sprintf("line %d, after the last column (%s)", row.Line, extra))
			}
			for i, c := range cols {
				if c == "" && i < len(rec) && rec[i] != "" && unnamed[i] {
					plan.Ignored = append(plan.Ignored, fmt.Sprintf("column %d, which has no name", i+1))
					unnamed[i] = false
				}
			}
			rec = usedCells(cols, rec)
		}
		if filled(rec) == 0 {
			if filled(row.Cells) > 0 {
				plan.Unread = append(plan.Unread, fmt.Sprintf("line %d (nothing in the columns used)", row.Line))
			}
			continue
		}
		if strings.EqualFold(rec[0], ListTemplateRow) {
			continue
		}
		for i := range rec {
			if rec[i] == sheetimport.NoFormulaValue {
				return nil, plan, listError(fmt.Sprintf("Line %d has a formula without a saved result. Open the file in Excel, save it and choose it again.", row.Line))
			}
			rec[i] = strings.TrimSpace(cellBreaks.Replace(rec[i]))
			// Phone numbers, ZIP codes and product codes stay as they are.
			if cols != nil {
				switch used[i] {
				case "phone", "zip", "sku", "product", "order", "amount":
					continue
				}
			} else if kind == ListOrders {
				continue
			}
			var found bool
			if rec[i], found = dropPrivate(rec[i]); found {
				plan.Removed = true
			}
		}
		if filled(rec) == 0 {
			continue
		}
		// Each stays on its own line, so a line number means the same in the
		// owner's list and in the one shown back.
		kept.write(row.Line, rec)
		if len(recs) == ListMax[kind] {
			return nil, plan, listError(fmt.Sprintf("Add up to %d lines at a time. Split the list and add one part at a time.", ListMax[kind]))
		}
		recs = append(recs, listRec{line: row.Line, cols: used, cells: rec, allNotes: allNotes})
		for i, c := range used {
			if c == "notes" && allNotes || strings.HasPrefix(c, dayPrefix) || i >= len(rec) || rec[i] == "" {
				continue
			}
			for j := range i {
				if used[j] == c && rec[j] != "" {
					if rec[j] != rec[i] {
						second[i]++
					}
					break
				}
			}
		}
	}
	for i := range used {
		if n := second[i]; n > 0 {
			lines := "1 line"
			if n > 1 {
				lines = fmt.Sprintf("%d lines", n)
			}
			plan.Unread = append(plan.Unread, fmt.Sprintf("“%s” on %s that already had this from another column", plan.heading[i], lines))
		}
	}
	if hidden > 0 {
		plan.Unread = append(plan.Unread, fmt.Sprintf("%d hidden or filtered out in Excel (show them there to add them)", hidden))
	}
	if len(recs) == 0 && hidden > 0 {
		return nil, plan, listError("Every line of that sheet is hidden or filtered out in Excel. Show them there, save the file and choose it again.")
	}
	if len(recs) == 0 {
		return nil, plan, listError("The list is empty. Put one on each line.")
	}
	plan.Text = kept.String()
	return recs, plan, nil
}

func filled(rec []string) (n int) {
	for _, c := range rec {
		if c != "" {
			n++
		}
	}
	return n
}

// listWriter writes lines again, each where it was, so a line number means
// the same in both. Line 0 is the next one.
type listWriter struct{ staffListWriter }

func (w *listWriter) write(line int, rec []string) {
	if line == 0 {
		line = w.line + 1
	}
	w.staffListWriter.write(line, rec)
}

var (
	listSSN  = regexp.MustCompile(`(^|[^0-9-])[0-9]{3}[- ][0-9]{2}[- ][0-9]{4}($|[^0-9-])`)
	listCard = regexp.MustCompile(`[0-9](?:[ -]?[0-9]){12,18}`)
)

// dropPrivate takes Social Security and card numbers out of a cell.
func dropPrivate(s string) (string, bool) {
	out := listSSN.ReplaceAllString(s, "$1$2")
	out = listCard.ReplaceAllStringFunc(out, func(m string) string {
		if luhn(digits(m)) {
			return ""
		}
		return m
	})
	if out == s {
		return s, false
	}
	return strings.Join(strings.Fields(out), " "), true
}

func luhn(d string) bool {
	sum := 0
	for i := range len(d) {
		n := int(d[len(d)-1-i] - '0')
		if i%2 == 1 {
			if n *= 2; n > 9 {
				n -= 9
			}
		}
		sum += n
	}
	return sum%10 == 0
}

var (
	listClock   = regexp.MustCompile(`[T ]+[0-9]{1,2}:[0-9]{2}.*$`)
	listNumeric = regexp.MustCompile(`^([0-9]{1,2})(?:[/-]([0-9]{1,2})|[/.-]([0-9]{1,2})[/.-]([0-9]{4}|[0-9]{2}))$`)
)

// listDate reads a day as people write it. ok is false when s isn't a day;
// problem is set when it is one that can't be used. A day without a year is
// the next one.
func listDate(s string, today time.Time, country string) (d time.Time, ok bool, problem string) {
	s = strings.ToLower(strings.Join(strings.Fields(listClock.ReplaceAllString(s, "")), " "))
	switch s {
	case "today":
		return today, true, ""
	case "tomorrow":
		return today.AddDate(0, 0, 1), true, ""
	}
	for i := range 7 {
		d := today.AddDate(0, 0, i)
		if name := strings.ToLower(d.Weekday().String()); s == name || s == name[:3] {
			return d, true, ""
		}
	}
	next := func(d time.Time) time.Time {
		// Feb 29 without a year waits for a leap year.
		for y := today.Year(); ; y++ {
			if c := time.Date(y, d.Month(), d.Day(), 0, 0, 0, 0, time.UTC); c.Day() == d.Day() && !c.Before(today) {
				return c
			}
		}
	}
	if m := listNumeric.FindStringSubmatch(s); m != nil {
		// 3.25 is a price, not March 25; 25.3.2027 is a day.
		a, b, year := atoi(m[1]), atoi(m[2]+m[3]), 2000 // a leap year
		if m[4] != "" {
			if year = atoi(m[4]); year < 100 {
				year += 2000
			}
		}
		month, day := a, b
		if country != "" && country != "US" && a != b {
			if a <= 12 && b <= 12 {
				return d, true, "This date can be read two ways. Write it as year-month-day, such as 2026-12-31."
			}
		}
		if month > 12 {
			month, day = b, a
		}
		d = time.Date(year, time.Month(month), day, 0, 0, 0, 0, time.UTC)
		if month < 1 || month > 12 || d.Day() != day || d.Year() < 2000 || d.Year() > 2100 {
			return d, true, "This is not a date. Write it such as 2026-12-31."
		}
		if m[4] == "" {
			d = next(d)
		}
		return d, true, ""
	}
	s = strings.NewReplacer(",", "", ".", "").Replace(s)
	for _, layout := range []string{"2006-1-2", "2006/1/2", "Jan 2 2006", "January 2 2006", "2 Jan 2006", "2 January 2006"} {
		if d, err := time.Parse(layout, s); err == nil {
			if d.Year() < 2000 || d.Year() > 2100 {
				return d, true, "This is not a date. Write it such as 2026-12-31."
			}
			return d, true, ""
		}
	}
	for _, layout := range []string{"Jan 2 2006", "January 2 2006", "2 Jan 2006", "2 January 2006"} {
		if d, err := time.Parse(layout, s+" 2000"); err == nil {
			return next(d), true, ""
		}
	}
	return time.Time{}, false, ""
}

func atoi(s string) (n int) {
	for _, c := range s {
		n = n*10 + int(c-'0')
	}
	return n
}

func nameKey(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }

// dayHasYear is false for a day written without its year ("12/24"): read a
// year earlier, it is another day. "Tomorrow" counts as without one too.
func dayHasYear(s string, today time.Time, country string) bool {
	now, _, _ := listDate(s, today, country)
	before, _, _ := listDate(s, today.AddDate(-1, 0, 0), country)
	return now.Equal(before)
}
