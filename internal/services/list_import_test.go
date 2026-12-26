package services

import (
	"context"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
)

func TestListDate(t *testing.T) {
	today := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC) // a Thursday
	for _, c := range []struct{ in, country, want string }{
		{"today", "US", "2026-12-24"}, {"Tomorrow", "US", "2026-12-25"}, {"thu", "US", "2026-12-24"}, {"Monday", "US", "2026-12-28"},
		{"2026-12-31", "US", "2026-12-31"}, {"2026-12-31T00:00:00Z", "US", "2026-12-31"}, {"12/31/2026 9:30 AM", "US", "2026-12-31"},
		{"1/5", "US", "2027-01-05"}, {"12/24", "US", "2026-12-24"}, {"2/29", "US", "2028-02-29"}, {"3/4/27", "US", "2027-03-04"},
		{"Jan 5", "US", "2027-01-05"}, {"January 5, 2027", "US", "2027-01-05"}, {"31 Dec", "US", "2026-12-31"},
		{"31/12/2026", "NP", "2026-12-31"}, {"5/6/2027", "NP", "bad"}, {"13/13/2026", "US", "bad"}, {"2/30/2027", "US", "bad"},
		{"3.25", "US", ""}, {"25.3.2027", "NP", "2027-03-25"}, {"grill", "US", ""}, {"", "US", ""}, {"555-1234", "US", ""},
	} {
		d, ok, bad := listDate(c.in, today, c.country)
		got := ""
		if bad != "" {
			got = "bad"
		} else if ok {
			got = d.Format(time.DateOnly)
		}
		if got != c.want {
			t.Errorf("%q in %s = %q, want %q", c.in, c.country, got, c.want)
		}
	}
}

func TestParseList(t *testing.T) {
	recs, plan, err := parseList(context.Background(), ListCustomers, []byte("Name,SSN,Phone,Zip,Notes\r\nMaria Lopez,000-12-3456,555-123-4567,75040-1234,card 4242 4242 4242 4242 ok\r\n"))
	if err != nil || len(recs) != 1 || !plan.Headings || strings.Join(plan.Ignored, ",") != "SSN" {
		t.Fatalf("%v %+v %+v", err, recs, plan)
	}
	if strings.Contains(plan.Text, "3456") || strings.Contains(plan.Text, "4242") || !plan.Removed {
		t.Errorf("private numbers came back: %q", plan.Text)
	}
	if r := recs[0]; r.get("phone") != "555-123-4567" || r.get("zip") != "75040-1234" || r.get("notes") != "card ok" {
		t.Errorf("cells: %+v", r)
	}
	// What is sent back reads the same again.
	again, plan2, err := parseList(context.Background(), ListCustomers, []byte(plan.Text))
	if err != nil || len(again) != 1 || plan2.Text != plan.Text || again[0].line != recs[0].line {
		t.Errorf("second read: %v %q, want %q", err, plan2.Text, plan.Text)
	}
	// Cells copied from a spreadsheet are separated by tabs.
	if recs, _, err := parseList(context.Background(), ListOrders, []byte("Customer\tItem\tQty\nMaria\tJuice, orange\t3")); err != nil || recs[0].get("product") != "Juice, orange" {
		t.Errorf("tabs: %v %+v", err, recs)
	}
	// Barcodes aren't card numbers.
	if recs, _, _ := parseList(context.Background(), ListOrders, []byte("Maria,4242424242424242,1")); recs[0].cells[1] == "" {
		t.Error("a product code was removed")
	}
	if recs, _, err := parseList(context.Background(), ListTasks, []byte(`Fix 6" pipe`)); err != nil || recs[0].cells[0] != `Fix 6" pipe` {
		t.Errorf("an inch mark: %v %+v", err, recs)
	}
	for name, src := range map[string]string{
		"empty": " \n", "only headings": "Task,Due\n", "never closed": "\"Clean\nMop\nSweep", "not a list": "PK\x00\x01",
		"too many": strings.Repeat("Mop\n", ListMax[ListTasks]+1), "too large": strings.Repeat("x", MaxListBytes+1),
	} {
		if _, _, err := parseList(context.Background(), ListTasks, []byte(src)); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	// A title above the column names is not a line of the list, and is named.
	recs, plan, err = parseList(context.Background(), ListTasks, []byte("Week 52\n\nTask,Due\nMop,today\nEXAMPLE (delete this row),today\n"))
	if err != nil || len(recs) != 1 || recs[0].line != 4 || len(plan.Unread) != 1 {
		t.Errorf("title: %v %+v %+v", err, recs, plan.Unread)
	}
	// Nothing past the last column name, or under a missing one, is lost in silence.
	if _, _, err := parseList(context.Background(), ListTasks, []byte("Task,Due\nClean, dry and mop,today\n")); err == nil || !strings.Contains(err.Error(), "Line 2 has more values") {
		t.Errorf("a value past the last column: %v", err)
	}
	if _, plan, err := parseList(context.Background(), ListTasks, []byte("Task,,Due\nMop,wet floor,today\nSweep,,today\nDust,shelf 2,today\n")); err != nil || len(plan.Ignored) != 1 {
		t.Errorf("a column without a name: %v %v", err, plan.Ignored)
	}
	// Two stray quotation marks can't hide a line inside another.
	if _, _, err := parseList(context.Background(), ListOrders, []byte("Customer,Product,Qty,Notes\nMaria,Juice,1,\"rush\nBob,Juice,5,x\"\n")); err == nil {
		t.Error("a line hidden by quotation marks was accepted")
	}
}

func TestOrderListKey(t *testing.T) {
	friday := time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
	o := domain.Order{CustomerID: 1, OrderDate: friday, Items: []domain.OrderItem{{ProductID: 2, Quantity: 3}}}
	next, grown := o, o
	next.OrderDate = friday.AddDate(0, 0, 1)
	grown.Items = append([]domain.OrderItem{{ProductID: 9, Quantity: 1}}, o.Items...)
	base := orderListKey(o, "101", false)
	for name, c := range map[string]struct {
		key  string
		same bool
	}{
		"another number":              {orderListKey(o, "102", false), false},
		"sent again the next day":     {orderListKey(next, "101", false), true},
		"sent again with a line more": {orderListKey(grown, "101", false), true},
		"the list gives another day":  {orderListKey(next, "101", true), false},
	} {
		if (c.key == base) != c.same {
			t.Errorf("%s: same order = %v, want %v", name, !c.same, c.same)
		}
	}
	if orderListKey(o, "", false) == orderListKey(next, "", false) || orderListKey(o, "", false) == orderListKey(grown, "", false) {
		t.Error("without a number, another day or other items are another order")
	}
}
