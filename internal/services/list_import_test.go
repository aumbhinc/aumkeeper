package services

import (
	"strings"
	"testing"
	"time"
)

func TestListDate(t *testing.T) {
	today := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC) // a Thursday
	for _, c := range []struct{ in, country, want string }{
		{"today", "US", "2026-12-24"}, {"Tomorrow", "US", "2026-12-25"}, {"thu", "US", "2026-12-24"}, {"Monday", "US", "2026-12-28"},
		{"2026-12-31", "US", "2026-12-31"}, {"2026-12-31T00:00:00Z", "US", "2026-12-31"}, {"12/31/2026 9:30 AM", "US", "2026-12-31"},
		{"1/5", "US", "2027-01-05"}, {"12/24", "US", "2026-12-24"}, {"2/29", "US", "2028-02-29"}, {"3/4/27", "US", "2027-03-04"},
		{"Jan 5", "US", "2027-01-05"}, {"January 5, 2027", "US", "2027-01-05"}, {"31 Dec", "US", "2026-12-31"},
		{"31/12/2026", "NP", "2026-12-31"}, {"5/6/2027", "NP", "bad"}, {"13/13/2026", "US", "bad"}, {"2/30/2027", "US", "bad"},
		{"grill", "US", ""}, {"", "US", ""}, {"555-1234", "US", ""},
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
	recs, plan, err := parseList(ListCustomers, []byte("Name,SSN,Phone,Zip,Notes\r\nMaria Lopez,000-12-3456,555-123-4567,75040-1234,card 4242 4242 4242 4242 ok\r\n"))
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
	again, plan2, err := parseList(ListCustomers, []byte(plan.Text))
	if err != nil || len(again) != 1 || plan2.Text != plan.Text || again[0].line != recs[0].line {
		t.Errorf("second read: %v %q, want %q", err, plan2.Text, plan.Text)
	}
	// Cells copied from a spreadsheet are separated by tabs.
	if recs, _, err := parseList(ListOrders, []byte("Customer\tItem\tQty\nMaria\tJuice, orange\t3")); err != nil || recs[0].get("product") != "Juice, orange" {
		t.Errorf("tabs: %v %+v", err, recs)
	}
	// Barcodes aren't card numbers.
	if recs, _, _ := parseList(ListOrders, []byte("Maria,4242424242424242,1")); recs[0].cells[1] == "" {
		t.Error("a product code was removed")
	}
	if recs, _, err := parseList(ListTasks, []byte(`Fix 6" pipe`)); err != nil || recs[0].cells[0] != `Fix 6" pipe` {
		t.Errorf("an inch mark: %v %+v", err, recs)
	}
	for name, src := range map[string]string{
		"empty": " \n", "only headings": "Task,Due\n", "never closed": "\"Clean\nMop\nSweep", "a workbook": "PK\x00\x01",
		"too many": strings.Repeat("Mop\n", ListMax[ListTasks]+1), "too large": strings.Repeat("x", MaxListBytes+1),
	} {
		if _, _, err := parseList(ListTasks, []byte(src)); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}
