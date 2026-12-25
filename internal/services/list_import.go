package services

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// Adding many tasks, customers or orders at once from a pasted list or a
// CSV (#1678). Staff lists came first and have their own rules
// (staff_bulk.go); these three share this file.

// MaxListBytes limits one pasted or uploaded list.
const MaxListBytes = 512 << 10

// What a list holds.
const (
	ListTasks     = "tasks"
	ListCustomers = "customers"
	ListOrders    = "orders"
)

// ListMax is how many lines one list may have.
var ListMax = map[string]int{ListTasks: 300, ListCustomers: 1000, ListOrders: 300}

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

	task     domain.Task
	customer domain.Customer
	order    domain.Order
	cells    [][]string // the row's lines again, to correct and send back
}

// ListPlan is what adding a list would do. Nothing is saved yet.
type ListPlan struct {
	Rows           []ListRow
	Add, Skip, Fix int
	Headings       bool
	Ignored        []string // columns not used
	// Text is the list to send back. It has only the columns that are used,
	// without numbers that look like a Social Security or card number;
	// Removed is set when one was taken out.
	Text    string
	Removed bool
	// Day is the business day that "today" and "Friday" were read from.
	Day time.Time
	// TaxRate is the sales tax added to orders, in percent.
	TaxRate float64

	heading []string
}

// ListResult is what adding a list did.
type ListResult struct {
	Added int
	// Left holds the rows that still need a fix, and Text their lines.
	Left    []ListRow
	Text    string
	Removed bool
}

// ListImportService reads the lists and saves them.
type ListImportService struct {
	Repo      *repository.ListImportRepository
	Tasks     *TaskService
	Staff     *StaffService
	Customers *CustomerService
	Products  *ProductService
	Orders    *OrderService
	Location  *time.Location
	Now       func() time.Time
}

// Plan says what adding the list would do. It saves nothing. day is the day
// an earlier check used, so that "tomorrow" still means the same after
// midnight; zero, or more than a day away, means today.
func (s *ListImportService) Plan(ctx context.Context, workspaceID int, kind string, src []byte, day time.Time) (ListPlan, error) {
	if workspaceID <= 0 {
		return ListPlan{}, ErrNoWorkspace
	}
	today := config.BusinessDate(s.Now(), config.BusinessLocation(ctx, s.Location))
	if d := today.Sub(day); d < -24*time.Hour || d > 24*time.Hour {
		day = today
	}
	recs, plan, err := parseList(kind, src)
	if err != nil {
		return ListPlan{}, err
	}
	plan.Day = day
	switch kind {
	case ListTasks:
		err = s.planTasks(ctx, workspaceID, &plan, recs)
	case ListCustomers:
		err = s.planCustomers(ctx, workspaceID, &plan, recs)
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
func (s *ListImportService) Add(ctx context.Context, workspaceID int, kind string, src []byte, day time.Time, by domain.User) (ListResult, error) {
	plan, err := s.Plan(ctx, workspaceID, kind, src, day)
	res := ListResult{Text: plan.Text, Removed: plan.Removed}
	if err != nil {
		return res, err
	}
	var tasks []domain.Task
	var customers []domain.Customer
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
		default:
			r.order.CreatedBy = by
			_, err := s.Orders.CreateOrder(ctx, r.order)
			var placed *AlreadyPlacedError
			var field *FieldError
			switch {
			case err == nil:
				res.Added++
			case errors.As(err, &placed):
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
		res.Added, err = s.Repo.AddTasks(ctx, workspaceID, tasks)
	case ListCustomers:
		res.Added, err = s.Repo.AddCustomers(ctx, workspaceID, customers)
	}
	if err != nil {
		return res, err
	}
	var left listWriter
	if len(res.Left) > 0 && plan.heading != nil {
		left.write(0, plan.heading)
	}
	for _, r := range res.Left {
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
		"product": "product", "product name": "product", "item": "product", "item name": "product", "sku": "sku", "product code": "sku", "barcode": "sku", "upc": "sku",
		"quantity": "quantity", "qty": "quantity", "count": "quantity",
		"date": "date", "order date": "date",
		"order": "order", "order number": "order", "order #": "order", "order no": "order", "order id": "order",
		"notes": "notes", "note": "notes", "order notes": "notes",
	},
}

// headingRow reads a heading row, or returns nil when rec isn't one.
func headingRow(kind string, rec []string) (cols, ignored []string) {
	cols = make([]string, len(rec))
	for i, h := range rec {
		if strings.Contains(h, "@") || len(digits(h)) >= 7 {
			return nil, nil
		}
		cols[i] = listHeadings[kind][strings.ToLower(strings.Join(strings.Fields(strings.ReplaceAll(h, "_", " ")), " "))]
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
		for i := range cols {
			if cols[i] == "description" {
				cols[i] = into
			}
		}
		if !has("title") {
			return nil, nil
		}
	case ListCustomers:
		if !has("name") && !has("first") && !has("company") {
			return nil, nil
		}
	default:
		if !has("customer") || !has("product") && !has("sku") {
			return nil, nil
		}
	}
	return cols, ignored
}

// listRec is one line of the list. cols is nil without a heading row.
type listRec struct {
	line  int
	cols  []string
	cells []string
}

// get is the first filled cell of a column.
func (r listRec) get(col string) string {
	for i, c := range r.cols {
		if c == col && i < len(r.cells) && r.cells[i] != "" {
			return r.cells[i]
		}
	}
	return ""
}

func parseList(kind string, src []byte) ([]listRec, ListPlan, error) {
	var plan ListPlan
	text, err := listText(src)
	if err != nil {
		return nil, plan, err
	}
	comma, text := staffListComma(text)
	r := csv.NewReader(strings.NewReader(text))
	r.Comma, r.FieldsPerRecord, r.LazyQuotes, r.TrimLeadingSpace = comma, -1, true, comma != '\t'

	var (
		recs   []listRec
		kept   listWriter
		cols   []string
		used   []string
		start  = true
		broken = strings.Count(text, `"`)%2 == 1
	)
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, plan, listError("The list could not be read. Check its commas and quotation marks.")
		}
		line, _ := r.FieldPos(0)
		for i := range rec {
			if broken && strings.Contains(rec[i], "\n") {
				return nil, plan, listError(fmt.Sprintf("A quotation mark on line %d is never closed. Remove it and check again.", line))
			}
			rec[i] = strings.TrimSpace(cellBreaks.Replace(rec[i]))
		}
		if allBlank(rec) {
			continue
		}
		if start {
			start = false
			if cols, plan.Ignored = headingRow(kind, rec); cols != nil {
				plan.Headings, plan.heading, used = true, usedCells(cols, rec), usedCells(cols, cols)
				kept.write(line, plan.heading)
				continue
			}
		}
		if cols != nil {
			rec = usedCells(cols, rec)
		}
		for i := range rec {
			// Phone numbers, ZIP codes and product codes stay as they are.
			if c := ""; cols != nil {
				if c = used[i]; c == "phone" || c == "zip" || c == "sku" || c == "product" || c == "order" {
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
		if allBlank(rec) {
			continue
		}
		kept.write(line, rec)
		if len(recs) == ListMax[kind] {
			return nil, plan, listError(fmt.Sprintf("Add up to %d lines at a time.", ListMax[kind]))
		}
		recs = append(recs, listRec{line: line, cols: used, cells: rec})
	}
	if len(recs) == 0 {
		return nil, plan, listError("The list is empty. Put one on each line.")
	}
	plan.Text = kept.String()
	return recs, plan, nil
}

// listText returns the list as UTF-8 with plain line ends (see StaffListText).
func listText(src []byte) (string, error) {
	if len(src) > MaxListBytes {
		return "", listError("The list is too large. Split it and add one part at a time.")
	}
	if bytes.IndexByte(src, 0) >= 0 {
		return "", listError("That file is not a text list. Save the spreadsheet as CSV, or copy its cells and paste them here.")
	}
	text := string(bytes.TrimPrefix(src, []byte{0xEF, 0xBB, 0xBF}))
	if !utf8.ValidString(text) {
		var b strings.Builder
		for _, c := range []byte(text) {
			switch {
			case c == 0x91 || c == 0x92:
				b.WriteByte('\'')
			case c == 0x96 || c == 0x97:
				b.WriteByte('-')
			case c >= 0x80 && c < 0xA0:
				return "", listError("Some letters in that file could not be read. Save it as CSV UTF-8, or copy its cells and paste them here.")
			default:
				b.WriteRune(rune(c))
			}
		}
		text = b.String()
	}
	return strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n"), nil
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
	listNumeric = regexp.MustCompile(`^([0-9]{1,2})[/.-]([0-9]{1,2})(?:[/.-]([0-9]{4}|[0-9]{2}))?$`)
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
		a, b, year := atoi(m[1]), atoi(m[2]), 2000 // a leap year
		if m[3] != "" {
			if year = atoi(m[3]); year < 100 {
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
		if m[3] == "" {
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
