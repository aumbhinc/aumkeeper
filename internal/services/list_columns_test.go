package services

import (
	"context"
	"slices"
	"strings"
	"testing"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/sheetimport"
)

func TestNearColumn(t *testing.T) {
	for _, c := range []struct{ kind, heading, value, want string }{
		{ListCustomers, "Phone daytime", "555-123-4567", "phone"},
		{ListCustomers, "Adress", "1 Main St", "street"},
		{ListCustomers, "Customer email", "a@example.com", "email"},
		{ListTasks, "Asigned to", "Maria", "staff"},
		{ListTasks, "Staff member assigned to", "Maria", "staff"},
		{ListTasks, "Task due date", "12/31/2026", "due"},
		{ListOrders, "Qunatity", "3", "quantity"},
		{ListExpenses, "Catagory", "Rent", "category"},
		{ListExpenses, "Amout", "84.20", "amount"},
		{ListSuppliers, "Supplier contact person", "Ana Diaz", "contact"},
		{ListSuppliers, "Adress", "1 Main St", "address"},
		{ListSuppliers, "Vendor website", "www.example.com", "website"},
		{ListSuppliers, "Email adress", "a@example.com", "email"},
		{ListSuppliers, "Acount number", "8812", ""},
		// What is in the column doesn't fit.
		{ListSuppliers, "Last contact", "12/01/2026", ""},
		{ListCustomers, "Mobile carrier", "Acme Mobile", ""},
		{ListCustomers, "Customer email", "", ""},
		{ListTasks, "Priority", "blue", ""},
		// Something else, or private.
		{ListCustomers, "Emergency phone", "555-123-4567", ""},
		{ListCustomers, "Phone id", "5551234567", ""},
		{ListCustomers, "State tax", "Texas", ""},
		{ListTasks, "Date of birth", "1/1/1990", ""},
		{ListTasks, "Date created", "1/1/2026", ""},
		{ListSuppliers, "Bank contact", "Ana", ""},
		// Money and quantities are never read from part of a name.
		{ListOrders, "Qty in stock", "40", ""},
		{ListOrders, "Quantity shipped", "2", ""},
		{ListExpenses, "Amount before tip", "10", ""},
		{ListExpenses, "Monthly amount", "10", ""},
		{ListCustomers, "Last visit", "Garland", ""},
		{ListCustomers, "Favorite color", "Blue", ""},
	} {
		if got := nearColumn(c.kind, c.heading, headingNames()[c.kind], []string{c.value}); got != c.want {
			t.Errorf("%s %q with %q = %q, want %q", c.kind, c.heading, c.value, got, c.want)
		}
	}
}

// Every name a near column gets is one the list knows, for the same column.
func TestListLabels(t *testing.T) {
	for kind, labels := range listLabels {
		for col, label := range labels {
			if got := headingNames()[kind][sheetimport.NormalizeHeader(label)]; got != col {
				t.Errorf("%s: %q is read as %q, want %q", kind, label, got, col)
			}
		}
		for _, col := range extraColumns[kind] {
			if labels[col] == "" {
				t.Errorf("%s: %s has no label", kind, col)
			}
		}
	}
}

func TestNearColumnsInAList(t *testing.T) {
	ctx := context.Background()
	src := "Name,Phone daytime,Customer ID,Customer notes\nMaria Lopez,555-123-4567,8812,Call first\n"
	recs, plan, err := parseList(ctx, ListCustomers, []byte(src))
	if err != nil || len(recs) != 1 || recs[0].get("phone") != "555-123-4567" || recs[0].get("notes") != "Call first" {
		t.Fatalf("%v %+v", err, recs)
	}
	if len(plan.Near) != 2 || plan.Near[0] != (ListNear{Heading: "Phone daytime", As: "Phone", CanLeave: true, at: 1}) || !slices.Equal(plan.Ignored, []string{"Customer ID"}) {
		t.Errorf("near %+v, not used %v", plan.Near, plan.Ignored)
	}
	if strings.Contains(plan.Text, "8812") || !strings.HasPrefix(plan.Text, "Name,Phone,Notes\n") {
		t.Errorf("sent back: %q", plan.Text)
	}
	// Sent back it reads the same, and a column can be left out.
	again, p2, err := parseList(ctx, ListCustomers, []byte(plan.Text))
	if err != nil || len(p2.Near) != 0 || p2.Text != plan.Text || again[0].get("phone") != "555-123-4567" {
		t.Errorf("second read: %v %+v", err, p2)
	}
	left, p3, err := parseList(ctx, ListCustomers, []byte(plan.Text), "Phone")
	if err != nil || left[0].get("phone") != "" || left[0].get("notes") != "Call first" || strings.Contains(p3.Text, "555") {
		t.Errorf("left out: %v %+v %q", err, left, p3.Text)
	}
	// What the list can't do without is not left out.
	if recs, _, err := parseList(ctx, ListCustomers, []byte("Name,Phone\nMaria Lopez,555-123-4567\n"), "Name"); err != nil || len(recs) != 1 {
		t.Errorf("the name was left out: %v %+v", err, recs)
	}
	// A customer called Clint is not a misspelt "Client".
	if recs, plan, err := parseList(ctx, ListCustomers, []byte("Clint,555-123-4567\nMaria,555-123-4568\n")); err != nil || len(recs) != 2 || plan.Headings {
		t.Errorf("a line was read as column names: %v %+v", err, recs)
	}
	// Of two columns with one name, the one that fits is read and renamed.
	src = "Name,Phone daytime,Phone daytime\nMaria Lopez,ask her,555-123-4567\n"
	if recs, plan, err := parseList(ctx, ListCustomers, []byte(src)); err != nil || recs[0].get("phone") != "555-123-4567" || !strings.HasPrefix(plan.Text, "Name,Phone\nMaria Lopez,555") {
		t.Errorf("two of one name: %v %q", err, plan.Text)
	}
	// Two that could both be the phone: neither is read, and both are named,
	// whichever comes first.
	for _, src := range []string{
		"Name,Home phone,Phone daytime\nMaria Lopez,555-000-0000,555-123-4567\n",
		"Name,Phone daytime,Home phone\nMaria Lopez,555-123-4567,555-000-0000\n",
	} {
		recs, plan, err := parseList(ctx, ListCustomers, []byte(src))
		if err != nil || recs[0].get("phone") != "" || len(plan.Near) != 0 || len(plan.Ignored) != 2 || strings.Contains(plan.Text, "555") {
			t.Errorf("two near names: %v %+v %q", err, plan, plan.Text)
		}
		if len(plan.Unclear) != 1 || plan.Unclear[0].As != "Phone" || len(plan.Unclear[0].Headings) != 2 {
			t.Errorf("not reported: %+v", plan.Unclear)
		}
	}
	// The exact name wins over a near one.
	if recs, plan, err := parseList(ctx, ListCustomers, []byte("Name,Work phone,Phone\nMaria Lopez,555-000-0000,555-123-4567\n")); err != nil || recs[0].get("phone") != "555-123-4567" || len(plan.Ignored) != 1 {
		t.Errorf("exact name: %v %+v", err, recs)
	}
}

// The notice stays when another column is left out, and only for a column
// that is still in the list.
func TestStillNear(t *testing.T) {
	was := []ListNear{{Heading: "Phone daytime", As: "Phone"}, {Heading: "Customer notes", As: "Notes"}, {Heading: "x", As: "Password"}}
	_, plan, err := parseList(context.Background(), ListCustomers, []byte("Name,Phone,Notes\nMaria Lopez,555-123-4567,Call first\n"), "Phone")
	if err != nil {
		t.Fatal(err)
	}
	if got := stillNear(ListCustomers, ListContext{Near: was}, plan); len(got) != 1 || got[0] != (ListNear{Heading: "Customer notes", As: "Notes", CanLeave: true}) {
		t.Errorf("still near: %+v", got)
	}
}

// A task's Description is its notes when there is a title, so "Task notes"
// is not read as well, and nothing hides the description.
func TestNearNotesBesideDescription(t *testing.T) {
	for _, src := range []string{
		"Task,Task notes,Description\nSweep,Earlier,Important\n",
		"Task,Description,Extra notes\nSweep,Important,Earlier\n",
		"Taks,Task notes,Due,Description\nSweep,Earlier,,Important\n",
	} {
		recs, plan, err := parseList(context.Background(), ListTasks, []byte(src))
		if err != nil || recs[0].get("title") != "Sweep" || recs[0].get("notes") != "Important" || len(plan.Ignored) != 1 {
			t.Errorf("%q: %v %+v, not used %v", src, err, recs, plan.Ignored)
			continue
		}
		if again, p2, err := parseList(context.Background(), ListTasks, []byte(plan.Text)); err != nil || again[0].get("notes") != "Important" || p2.Text != plan.Text {
			t.Errorf("%q sent back: %v %+v", src, err, again)
		}
	}
	// Without a title the description says what to do, and near notes are read.
	recs, plan, err := parseList(context.Background(), ListTasks, []byte("Description,Task notes\nSweep,Slowly\n"))
	if err != nil || recs[0].get("title") != "Sweep" || recs[0].get("notes") != "Slowly" || len(plan.Near) != 1 {
		t.Errorf("description only: %v %+v %+v", err, recs, plan.Near)
	}
}

// Two known names for one column: notes are kept from both, and of anything
// else the owner is told what was not used.
func TestTwoColumnsForOne(t *testing.T) {
	recs, plan, err := parseList(context.Background(), ListTasks, []byte("Task,Notes,Description\nSweep,Earlier,Important\nMop,Same,Same\n"))
	if err != nil || recs[0].get("notes") != "Earlier\nImportant" || recs[1].get("notes") != "Same" || len(plan.Unread) != 0 {
		t.Errorf("notes: %v %+v %v", err, recs, plan.Unread)
	}
	recs, plan, err = parseList(context.Background(), ListCustomers, []byte("Name,Phone,Mobile\nAna,555-123-4567,555-000-1111\nBen,,555-000-2222\nCy,555-123-9999,555-123-9999\n"))
	if err != nil || recs[0].get("phone") != "555-123-4567" || recs[1].get("phone") != "555-000-2222" {
		t.Fatalf("phones: %v %+v", err, recs)
	}
	if len(plan.Unread) != 1 || !strings.Contains(plan.Unread[0], "“Mobile” on 1 line") {
		t.Errorf("not told: %v", plan.Unread)
	}
	// An order is known again by its notes, so these are read as before.
	recs, plan, err = parseList(context.Background(), ListOrders, []byte("Customer,Product,Notes,Note\nAna,Cola,Gate 2,Call first\n"))
	if err != nil || recs[0].get("notes") != "Gate 2" || len(plan.Unread) != 1 {
		t.Errorf("order notes: %v %+v %v", err, recs, plan.Unread)
	}
}

// A whole name beside a first or last name keeps all of it.
func TestWholeName(t *testing.T) {
	for _, c := range []struct {
		name, first, last, company string
		want                       [3]string
		note, problem              bool
	}{
		{"Maria Lopez", "Maria", "", "", [3]string{"Maria", "Lopez", ""}, false, false},
		{"Peter Brown", "", "Brown", "", [3]string{"Peter", "Brown", ""}, false, false},
		{"Lopez, Maria", "Maria", "", "", [3]string{"Maria", "Lopez", ""}, false, false},
		// The name given on its own is kept, whatever the other looks like.
		{"Maria Elena Lopez", "Maria", "", "", [3]string{"Maria", "Elena Lopez", ""}, false, false},
		{"Maria Elena Lopez", "Maria Elena", "", "", [3]string{"Maria Elena", "Lopez", ""}, false, false},
		{"Ana de la Cruz", "", "de la Cruz", "", [3]string{"Ana", "de la Cruz", ""}, false, false},
		{"Ana de la Cruz", "Ana", "", "", [3]string{"Ana", "de la Cruz", ""}, false, false},
		{"de la Cruz, Ana", "", "de la Cruz", "", [3]string{"Ana", "de la Cruz", ""}, false, false},
		{"de la Cruz, Ana", "Ana", "", "", [3]string{"Ana", "de la Cruz", ""}, false, false},
		{"John John", "John", "", "", [3]string{"John", "John", ""}, false, false},
		{"John John", "", "John", "", [3]string{"John", "John", ""}, false, false},
		{"John John John", "", "John", "", [3]string{"John John", "John", ""}, false, false},
		{"Charlotte Church", "", "Church", "", [3]string{"Charlotte", "Church", ""}, false, false},
		{"Maria Lopez Jr", "", "Lopez", "", [3]string{"Maria", "Lopez Jr", ""}, false, false},
		{"Dr Maria Lopez", "Maria", "", "", [3]string{"Dr Maria", "Lopez", ""}, false, false},
		{"Lopez, Maria Elena", "Maria", "", "", [3]string{"Maria Elena", "Lopez", ""}, false, false},
		{"John Smith, John", "John", "", "", [3]string{"John", "John Smith", ""}, false, false},
		{"John Smith, John", "", "John Smith", "", [3]string{"John", "John Smith", ""}, false, false},
		{"Smith John, John", "John", "", "", [3]string{"John", "Smith John", ""}, false, false},
		{"Church, Charlotte", "Charlotte", "", "", [3]string{"Charlotte", "Church", ""}, false, false},
		{"Maria Lopez, Jr", "Maria", "", "", [3]string{"Maria", "Lopez, Jr", ""}, false, false},
		// A last name in the middle: the two disagree.
		{"Maria Elena Lopez", "", "Elena", "", [3]string{"", "Elena", ""}, false, true},
		{"Lopez", "Maria", "", "", [3]string{"Maria", "Lopez", ""}, false, false},
		{"Maria", "", "Lopez", "", [3]string{"Maria", "Lopez", ""}, false, false},
		{"maria lopez", "Maria", "Lopez", "", [3]string{"Maria", "Lopez", ""}, false, false},
		{"Maria", "Maria", "", "", [3]string{"Maria", "", ""}, false, false},
		{"Corner Store", "Maria", "Lopez", "", [3]string{"Maria", "Lopez", "Corner Store"}, false, false},
		{"Corner Store", "Maria", "", "", [3]string{"Maria", "", "Corner Store"}, false, false},
		{"Maria Elena Lopez", "Maria", "Lopez", "", [3]string{"Maria", "Lopez", ""}, true, false},
		{"Ana Diaz", "Maria", "", "", [3]string{"Maria", "", ""}, false, true},
	} {
		x := domain.Customer{FirstName: c.first, LastName: c.last, Company: c.company}
		note, problem := wholeName(&x, c.name)
		if got := [3]string{x.FirstName, x.LastName, x.Company}; got != c.want || (note != "") != c.note || (problem != "") != c.problem {
			t.Errorf("%q with %q %q = %q, note %q, problem %q", c.name, c.first, c.last, got, note, problem)
		}
	}
}
