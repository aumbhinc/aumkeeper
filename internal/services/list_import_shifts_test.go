package services

import (
	"context"
	"testing"
	"time"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
)

func TestReadTimes(t *testing.T) {
	for in, want := range map[string]string{
		"9-5": "09:00-17:00?", "9am-5pm": "09:00-17:00", "9 AM – 5:30 PM": "09:00-17:30", "9:00am to 1:00pm": "09:00-13:00",
		"09:00-17:00": "09:00-17:00", "9:00-17:00": "09:00-17:00", "22:00-06:00": "22:00-06:00", "12:00-20:00": "12:00-20:00",
		"9-5pm": "09:00-17:00", "11-7am": "23:00-07:00", "11pm-7": "23:00-07:00", "12-8": "12:00-20:00?", "4-12": "16:00-00:00?",
		"5-10": "17:00-22:00?", "6-2": "06:00-14:00?", "noon-8pm": "12:00-20:00", "8pm-midnight": "20:00-00:00", "9p-5a": "21:00-05:00",
		"930-530": "09:30-17:30?", "930am-530pm": "09:30-17:30", "0900-1700": "09:00-17:00", "9 a.m. - 5 p.m.": "09:00-17:00",
		"9-1, 5-9": "09:00-13:00? 17:00-21:00?", "9am-1pm / 5pm-9pm": "09:00-13:00 17:00-21:00",
		"9am-5pm Cashier": "09:00-17:00 [Cashier]", "9-5 assistant": "09:00-17:00? [assistant]", "Deli (6am-2pm)": "06:00-14:00 [Deli]",
		"9": "bad", "open-close": "bad", "9am-close": "bad", "25-30": "bad", "13pm-2pm": "bad", "9-5 or 10": "bad", "maybe": "bad",
	} {
		times, rest, ok := readTimes(in)
		got := ""
		for i, s := range times {
			if i > 0 {
				got += " "
			}
			got += clockOf(s.start) + "-" + clockOf(s.end)
			if s.guessed {
				got += "?"
			}
		}
		if rest != "" {
			got += " [" + rest + "]"
		}
		if !ok {
			got = "bad"
		}
		if got != want {
			t.Errorf("%q = %q, want %q", in, got, want)
		}
	}
}

func TestDayColumn(t *testing.T) {
	for _, h := range []string{"Mon", "tues", "Thursday", "Sun.", "Mon 12/28", "Monday, Dec 28", "2026-12-28", "12/28/2026"} {
		if !dayColumn(h) {
			t.Errorf("%q is a day", h)
		}
	}
	for _, h := range []string{"", "Month", "Total", "Position", "Sunny", "Hours", "40"} {
		if dayColumn(h) {
			t.Errorf("%q is not a day", h)
		}
	}
}

func TestListAmount(t *testing.T) {
	usd, npr := currency.For("USD"), currency.For("NPR")
	for _, c := range []struct {
		in    string
		cur   currency.Currency
		cents int64
	}{
		{"1500", usd, 150000}, {"$84.20", usd, 8420}, {"1,234.50", usd, 123450}, {"USD 5", usd, 500}, {"0.1", usd, 10},
		{"12,34,567.00", npr, 123456700}, {"Rs 500", npr, 50000},
		// Two ways to read it, another currency, a refund, nothing.
		{"3,00", usd, 0}, {"1.234,50", usd, 0}, {"$5", npr, 0}, {"Rs 500", usd, 0}, {"-5", usd, 0}, {"(5.00)", usd, 0}, {"1.005", usd, 0}, {"", usd, 0}, {"0", usd, 0}, {"1e3", usd, 0}, {"ten", usd, 0},
	} {
		got, problem := listAmount(c.in, c.cur)
		if got != c.cents || (problem == "") != (c.cents > 0) {
			t.Errorf("%q in %s = %d %q, want %d", c.in, c.cur.Code, got, problem, c.cents)
		}
	}
}

func TestListHeadings(t *testing.T) {
	for kind, src := range map[string]string{
		ListShifts:    "Week of Dec 28\n,Mon,Tue,Wed,Thu,Fri,Sat,Sun\nMaria,9-5,off,9-5,,,,\n",
		ListSuppliers: "Vendor Name,Payment Terms\nGarland Beverage,Net 30\n",
		ListExpenses:  "Date,Payee,Amount\n2026-12-01,City Water,84.20\n",
	} {
		recs, plan, err := parseList(context.Background(), kind, []byte(src))
		if err != nil || !plan.Headings || len(recs) != 1 {
			t.Errorf("%s: %v %+v %+v", kind, err, recs, plan)
			continue
		}
		if again, p2, err := parseList(context.Background(), kind, []byte(plan.Text)); err != nil || len(again) != 1 || p2.Text != plan.Text {
			t.Errorf("%s read again: %v %q, want %q", kind, err, p2.Text, plan.Text)
		}
	}
}

func TestListExpenseKey(t *testing.T) {
	e := domain.LedgerEntry{Date: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), Category: "Rent", Amount: 5}
	if listExpenseKey(e, 0) == listExpenseKey(e, 1) || len(listExpenseKey(e, 0)) > 64 {
		t.Error("two alike lines need two short keys")
	}
}

// The customer and order samples (api/handlers/list_import.go) name columns
// the lists know.
func TestSampleHeadings(t *testing.T) {
	for kind, names := range map[string][]string{
		ListCustomers: {"Name", "Company", "Phone", "Email", "Address", "City", "State", "ZIP", "Notes"},
		ListOrders:    {"Customer", "Product or SKU", "Quantity", "Date", "Order number", "Notes"},
	} {
		if cols, ignored, _, _ := headingRow(kind, names, nil, nil); cols == nil || len(ignored) > 0 {
			t.Errorf("%s: not read: %v", kind, ignored)
		}
	}
}
