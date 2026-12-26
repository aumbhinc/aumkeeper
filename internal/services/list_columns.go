package services

import (
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"aumkeeper/internal/sheetimport"
)

// Columns with a near name (#1725). "Phone daytime" and "Adress" are read as
// Phone and Address when what is in them fits, and the check page says so.
// Only rules are used: nothing in the list leaves AumKeeper.

// ListNear is a column read under another name than the one it has.
type ListNear struct {
	Heading  string // as in the list
	As       string // the name it was read as, and has in ListPlan.Text
	CanLeave bool   // the list still works without it
	at       int    // which column it is
}

// ListUnclear is two or more columns that could each be As. None is read:
// the owner says which by naming it.
type ListUnclear struct {
	Headings []string
	As       string
}

// listLabels are the names the pages use for the columns.
var listLabels = map[string]map[string]string{
	ListTasks: {"title": "Task", "staff": "Assigned to", "due": "Due date", "priority": "Priority", "repeat": "Repeat", "notes": "Notes"},
	ListCustomers: {"name": "Name", "first": "First name", "last": "Last name", "company": "Company", "email": "Email", "phone": "Phone",
		"street": "Address", "city": "City", "state": "State", "zip": "ZIP", "notes": "Notes"},
	ListOrders: {"customer": "Customer", "product": "Product", "sku": "SKU", "quantity": "Quantity", "date": "Date", "order": "Order number", "notes": "Notes"},
	ListShifts: {"staff": "Staff", "date": "Date", "start": "Start", "end": "End", "times": "Hours", "position": "Position", "notes": "Notes"},
	ListSuppliers: {"name": "Supplier", "contact": "Contact", "email": "Email", "phone": "Phone", "terms": "Payment terms",
		"lead": "Lead time days", "address": "Address", "website": "Website", "notes": "Notes"},
	ListExpenses: {"date": "Date", "amount": "Amount", "category": "Category", "vendor": "Paid to", "about": "Description", "notes": "Notes"},
}

// extraColumns are the ones a list works without. Only these are read from
// a longer name; the others, money and quantities among them, only when the
// name is misspelt.
var extraColumns = map[string][]string{
	ListTasks:     {"staff", "due", "priority", "repeat", "notes"},
	ListCustomers: {"email", "phone", "street", "city", "state", "zip", "notes"},
	ListOrders:    {"notes"},
	ListShifts:    {"position", "notes"},
	ListSuppliers: {"contact", "email", "phone", "terms", "lead", "address", "website", "notes"},
	ListExpenses:  {"category", "vendor", "about", "notes"},
}

// notNear are words that make a column something else, or private.
var notNear = []string{"id", "number", "code", "birth", "birthday", "dob", "ssn", "social", "security", "bank", "routing", "account", "card",
	"tax", "emergency", "hire", "hired", "created", "updated", "modified", "price", "cost", "total", "balance", "pay", "wage", "wages", "rate",
	"salary", "limit", "fax", "old", "previous", "status", "completed", "count", "no", "not", "opt"}

// broadNames say too little when they are only part of a longer name.
var broadNames = []string{"first", "last", "date", "day", "name", "who", "item", "item name", "shift", "time", "times", "hours", "company", "store",
	"account", "account name", "type", "kind", "job", "rep", "expense", "town", "cell", "memo", "details"}

// nearColumn is the column that heading h most likely is, or "". names are
// the kind's known names, values what is in the column.
func nearColumn(kind, h string, names map[string]string, values []string) string {
	h = sheetimport.NormalizeHeader(h)
	words := strings.Fields(h)
	if len(words) == 0 || slices.ContainsFunc(words, func(w string) bool { return slices.Contains(notNear, w) }) {
		return ""
	}
	best, size, clash := "", 0, false
	pick := func(col string, n int) {
		switch {
		case n > size:
			best, size, clash = col, n, false
		case n == size && col != best:
			clash = true
		}
	}
	for name, col := range names {
		if listLabels[kind][col] == "" {
			continue
		}
		off := 1
		if len(name) >= 8 {
			off = 2
		}
		if len(name) >= 5 && editDistance(h, name) <= off {
			pick(col, 1000+len(name)-editDistance(h, name)*20)
		} else if len(name) >= 3 && slices.Contains(extraColumns[kind], col) && !slices.Contains(broadNames, name) &&
			strings.Contains(" "+h+" ", " "+name+" ") {
			pick(col, len(name))
		}
	}
	if clash || best == "" || !columnFits(best, values) {
		return ""
	}
	return best
}

// columnFits says whether four in five of the values look right for col.
func columnFits(col string, values []string) bool {
	day := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	isDay := func(v string) bool { _, ok, _ := listDate(v, day, "US"); return ok }
	fits := func(v string) bool {
		switch col {
		case "due", "date":
			return isDay(v)
		case "email":
			return strings.Contains(v, "@")
		case "phone":
			return phoneLike(v) && len(digits(v)) >= 7
		case "zip":
			return digits(v) != "" && len(v) <= 10
		case "priority":
			return listPriorities[nameKey(v)] != ""
		case "repeat":
			return listRepeats[nameKey(v)] != "" || listNever[nameKey(v)]
		case "lead":
			return len(digits(v)) >= 1 && len(digits(v)) <= 3
		case "quantity":
			n, err := strconv.Atoi(v)
			return err == nil && n > 0
		case "amount":
			return digits(v) != "" && !strings.ContainsFunc(v, unicode.IsLetter)
		case "start", "end":
			_, ok := readClock(v)
			return ok
		case "times":
			_, _, ok := readTimes(v)
			return ok || notWorking[nameKey(v)]
		case "sku", "order", "product", "title", "company":
			return !strings.Contains(v, "@")
		case "website":
			return strings.Contains(v, ".") && !strings.ContainsAny(v, "@ ")
		case "street", "address", "terms", "about", "notes":
			return !isDay(v) && !strings.Contains(v, "@")
		}
		return !isDay(v) && digits(v) == "" && !strings.Contains(v, "@") // a name of someone or something
	}
	seen, good := 0, 0
	for _, v := range values {
		if v = strings.TrimSpace(v); v == "" {
			continue
		}
		if seen++; fits(v) {
			good++
		}
	}
	return seen > 0 && good*5 >= seen*4
}

// editDistance is how many letters must be added, dropped, changed or
// swapped with the next to turn a into b.
func editDistance(a, b string) int {
	x, y := []rune(a), []rune(b)
	d := make([][]int, len(x)+1)
	for i := range d {
		d[i] = make([]int, len(y)+1)
		d[i][0] = i
	}
	for j := range d[0] {
		d[0][j] = j
	}
	for i := 1; i <= len(x); i++ {
		for j := 1; j <= len(y); j++ {
			same := 1
			if x[i-1] == y[j-1] {
				same = 0
			}
			d[i][j] = min(d[i-1][j]+1, d[i][j-1]+1, d[i-1][j-1]+same)
			if i > 1 && j > 1 && x[i-1] == y[j-2] && x[i-2] == y[j-1] {
				d[i][j] = min(d[i][j], d[i-2][j-2]+1)
			}
		}
	}
	return d[len(x)][len(y)]
}

// nearColumns fills the columns of a heading row that have no known name.
// Two that would both become the same column are left unread and returned in
// unclear. A row without any known name is a line of the list, not a heading.
func nearColumns(kind string, rec, cols []string, below []sheetimport.Row) (near []ListNear, unclear []ListUnclear) {
	known := 0
	for _, c := range cols {
		if c != "" {
			known++
		}
	}
	if known == 0 {
		return nil, nil
	}
	found := map[string][]int{} // the columns each could be read from
	var order []string
	for i, h := range rec {
		if cols[i] != "" || h == "" {
			continue
		}
		var values []string
		for _, row := range below {
			if i < len(row.Cells) && !row.Hidden {
				values = append(values, row.Cells[i])
			}
			if len(values) == 200 {
				break
			}
		}
		col := nearColumn(kind, h, headingNames()[kind], values)
		if col == "" || slices.Contains(cols, col) {
			continue
		}
		if found[col] == nil {
			order = append(order, col)
		}
		found[col] = append(found[col], i)
	}
	for _, col := range order {
		at, as := found[col], listLabels[kind][col]
		if len(at) > 1 {
			u := ListUnclear{As: as}
			for _, i := range at {
				u.Headings = append(u.Headings, rec[i])
			}
			unclear = append(unclear, u)
			continue
		}
		cols[at[0]] = col
		near = append(near, ListNear{Heading: rec[at[0]], As: as, CanLeave: slices.Contains(extraColumns[kind], col), at: at[0]})
	}
	return near, unclear
}

// stillNear is the part of in.Near that the list still has.
func stillNear(kind string, in ListContext, plan ListPlan) (near []ListNear) {
	for _, n := range in.Near {
		col := headingNames()[kind][sheetimport.NormalizeHeader(n.As)]
		if n.As == "" || n.As != listLabels[kind][col] || !slices.Contains(plan.heading, n.As) ||
			slices.ContainsFunc(append(near, plan.Near...), func(o ListNear) bool { return o.As == n.As }) {
			continue
		}
		n.CanLeave = slices.Contains(extraColumns[kind], col)
		near = append(near, n)
	}
	return near
}
