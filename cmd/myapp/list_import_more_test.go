package main

import (
	"bytes"
	"context"
	"fmt"
	"html"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// An owner adds a schedule, suppliers and expenses from lists (#1705).
func TestListImportShiftsSuppliersExpenses(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_list_import_more")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	staff := services.NewStaffService(repository.NewStaffRepository(repos))
	schedule := services.NewScheduleService(repository.NewShiftRepository(repos), repository.NewPayrollRepository(repos))
	now := func() time.Time { return time.Date(2026, 12, 25, 15, 0, 0, 0, time.UTC) } // a Friday
	h := handlers.NewListImportHandler(render.NewRenderer(loadTemplates(t), false), &services.ListImportService{
		Repo: repository.NewListImportRepository(repos), Staff: staff, Tasks: services.NewTaskService(repository.NewTaskRepository(repos)),
		Schedule: schedule, Ledger: services.NewLedgerService(repository.NewLedgerRepository(repos), time.UTC),
		Books: repository.NewBooksLock(repos), Location: time.UTC, Now: now,
	})
	owner := newAccount(t, ctx, pool, "owner@example.com")
	owner.Role = domain.RoleOwner
	other := newAccount(t, ctx, pool, "other@example.com")
	other.Role = domain.RoleOwner
	ws := owner.Workspace.ID
	send := func(acct domain.Account, target, list, file string) *httptest.ResponseRecorder {
		var body bytes.Buffer
		m := multipart.NewWriter(&body)
		_ = m.WriteField("list", list)
		_ = m.WriteField("week", "2026-12-30")
		if file != "" {
			f, _ := m.CreateFormFile("file", "list.csv")
			_, _ = f.Write([]byte(file))
		}
		_ = m.Close()
		req := httptest.NewRequest(http.MethodPost, target, &body)
		req.Header.Set("Content-Type", m.FormDataContentType())
		rec := httptest.NewRecorder()
		asAccount(acct, h).ServeHTTP(rec, req)
		return rec
	}
	hidden := regexp.MustCompile(`(?s)<textarea name="list" hidden>\n?(.*?)</textarea>`)
	check := func(kind, list, file string, want ...string) string {
		t.Helper()
		rec := send(owner, "/"+kind+"/import", list, file)
		page := html.UnescapeString(rec.Body.String())
		for _, s := range want {
			if rec.Code != http.StatusOK || !strings.Contains(page, s) {
				t.Errorf("%s check (%d) is missing %q", kind, rec.Code, s)
			}
		}
		if m := hidden.FindStringSubmatch(page); m != nil {
			return m[1]
		}
		return ""
	}
	commit := func(kind, list string) {
		t.Helper()
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				if rec := send(owner, "/"+kind+"/import/commit", list, ""); rec.Code != http.StatusSeeOther && rec.Code != http.StatusOK {
					t.Errorf("%s commit: %d", kind, rec.Code)
				}
			})
		}
		wg.Wait()
	}
	count := func(q string, args ...any) (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, q, args...).Scan(&n); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		return n
	}
	for _, s := range []domain.Staff{{FirstName: "Maria", LastName: "Lopez"}, {FirstName: "Sam", LastName: "King"}} {
		s.WorkspaceID = ws
		if _, err := staff.CreateStaff(ctx, s); err != nil {
			t.Fatal(err)
		}
	}

	// A week's grid, as kept in a spreadsheet: 28 Dec 2026 is its Monday.
	grid := "Week 53\n\nName,Mon,Tue,Wed,Thu,Fri,Sat,Sun,Total\nMaria,9-5,off,\"9am-1pm, 5pm-9pm\",,10pm-6am,,,28\nSam King,9am-5pm Cashier,,,,,,,8\nZoe,9-5,,,,,,,8\n"
	list := check("schedule", "", grid, "5 to add", "1 to fix", "Not used: Total", "Not read: line 1 (Week 53)", "1 marked as off", "1 had no am or pm",
		"Mon, Dec 28, 2026 · 9am – 5pm · Cashier", "Fri, Jan 1, 2027 · 10pm – 6am", "Nobody on your staff list is called Zoe")
	commit("schedule", list)
	if n := count("SELECT count(*) FROM shifts WHERE workspace_id = $1 AND published_at IS NULL", ws); n != 5 {
		t.Errorf("draft shifts = %d, want 5", n)
	}
	if n := count("SELECT count(*) FROM shifts WHERE workspace_id = $1 AND starts_at = '2027-01-01 22:00+00' AND ends_at = '2027-01-02 06:00+00'", ws); n != 1 {
		t.Error("the night shift is wrong")
	}
	check("schedule", "Maria, Monday, 9am-5pm\nMaria, 2026-12-28, 4pm-8pm\nSam, Tue, 9am-1pm\nSam, Tue, noon-5pm\nSam, Tue, whenever", "",
		"1 to add", "1 skipped", "3 to fix", "already on the schedule", "Maria Lopez already works 9am – 5pm on the schedule", "in this list", "can't be read")

	// Suppliers.
	list = check("purchasing", "", "Vendor,Contact,Phone,Email,Terms,Lead time (days),Bank account\nGarland Beverage,Ana Diaz,555-123-4567,ana@example.com,Net 30,7,123456789\nFresh Bakery,,,not-an-email,,soon,\ngarland  beverage,,,,,,\n",
		"2 to add", "1 skipped", "Not used: Bank account", "Email left out", "Lead time left out", "7 days to deliver")
	if strings.Contains(list, "123456789") {
		t.Error("a bank account number was sent back")
	}
	commit("purchasing", list)
	if n := count("SELECT count(*) FROM suppliers WHERE workspace_id = $1", ws); n != 2 {
		t.Errorf("suppliers = %d, want 2", n)
	}
	if n := count("SELECT lead_time_days FROM suppliers WHERE workspace_id = $1 AND name = 'Garland Beverage' AND terms = 'Net 30'", ws); n != 7 {
		t.Errorf("lead time = %d", n)
	}

	// The profile's columns (#1731).
	list = check("purchasing", "", "Vendor,Kind,Address,Website,Account number\nCity Power,Running costs,1 Main St,www.citypower.test,CP-9\nOdd Kind,services,,,\n",
		"2 to add", "Running costs", "1 Main St", "Account CP-9", "Kind left out")
	commit("purchasing", list)
	if n := count("SELECT count(*) FROM suppliers WHERE workspace_id = $1 AND name = 'City Power' AND kind = 'non_inventory' AND address = '1 Main St' AND website = 'www.citypower.test' AND account_number = 'CP-9'", ws); n != 1 {
		t.Error("the profile columns were not saved")
	}
	if n := count("SELECT count(*) FROM suppliers WHERE workspace_id = $1 AND name = 'Odd Kind' AND kind = 'inventory'", ws); n != 1 {
		t.Error("an unreadable kind is not stock for sale")
	}

	// Expenses.
	list = check("ledger", "", "Date,Category,Payee,Amount,Type\n12/1/2026,rent,Oak Properties,\"1,500.00\",Expense\n12/3/2026,Parking,City,5,\n12/3/2026,Parking,City,5,\n12/4/2026,Sales,,900,Income\n12/5/2026,Supplies,,\"3,00\",\n12/30/2026,Supplies,,4,\n12/6,Supplies,,4,\n",
		"3 to add", "4 to fix", "Oak Properties", "Total $1,500.00", "Parking is a new category", "The same as an earlier line", "marked Income", "amount can't be read", "has not come yet", "Write the year")
	commit("ledger", list)
	if n := count("SELECT count(*) FROM ledger_entries WHERE workspace_id = $1 AND kind = 'expense'", ws); n != 3 {
		t.Errorf("expenses = %d, want 3", n)
	}
	if n := count("SELECT (sum(amount) * 100)::int FROM ledger_entries WHERE workspace_id = $1", ws); n != 151000 {
		t.Errorf("total = %d cents, want 151000", n)
	}
	check("ledger", "", "Date,Category,Payee,Amount\n12/1/2026,Rent,Oak Properties,1500\n12/1/2026,Rent,Oak,1500\n", "1 to add", "1 skipped", "already added from a list", "already has an expense of this amount")
	if err := repository.NewBooksLock(repos).Close(ctx, ws, owner.User.ID, time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	check("ledger", "2026-12-09, Supplies, Tape, 4", "", "0 to add", "books are closed through Dec 10, 2026")

	// The sample file reads back as nothing to add, whatever is left in it.
	for _, kind := range []string{"tasks", "customers", "orders", "schedule", "purchasing", "ledger"} {
		get := httptest.NewRecorder()
		asAccount(owner, h).ServeHTTP(get, httptest.NewRequest(http.MethodGet, "/"+kind+"/import/template", nil))
		if get.Code != http.StatusOK || !strings.Contains(get.Body.String(), services.ListTemplateRow) {
			t.Fatalf("%s sample: %d", kind, get.Code)
		}
		if page := send(owner, "/"+kind+"/import", "", get.Body.String()).Body.String(); !strings.Contains(page, "The list is empty") {
			t.Errorf("%s: the sample's example row was read", kind)
		}
		// Every column of the sample is one the page reads.
		if kind != "customers" && kind != "orders" {
			filled := strings.Replace(get.Body.String(), services.ListTemplateRow, "Maria Lopez", 1)
			if page := send(owner, "/"+kind+"/import", "", filled).Body.String(); !strings.Contains(page, "read as column names") || strings.Contains(page, "Not used:") {
				t.Errorf("%s: the sample has a column that is not read", kind)
			}
		}
	}

	// Another business sees none of it, and members can't use the pages.
	if page := send(other, "/schedule/import", "Maria Lopez, Mon, 9am-5pm", "").Body.String(); !strings.Contains(page, "Nobody on your staff list") {
		t.Error("another business's staff were found")
	}
	if page := send(other, "/purchasing/import", "Garland Beverage", "").Body.String(); !strings.Contains(page, "1 to add") {
		t.Error("another business's suppliers were compared")
	}
	member := owner
	member.Role = domain.RoleMember
	for _, kind := range []string{"schedule", "purchasing", "ledger"} {
		if rec := send(member, "/"+kind+"/import/commit", "x", ""); rec.Code != http.StatusForbidden {
			t.Errorf("member %s: %d", kind, rec.Code)
		}
	}

	// The order's targets, with room to spare: 500 tasks in a minute, and a
	// week for 100 people in 30 seconds.
	var people, tasks strings.Builder
	people.WriteString("Name,Mon,Tue,Wed,Thu,Fri,Sat,Sun\n")
	for i := range 100 {
		name := fmt.Sprintf("Person%d Test", i)
		if _, err := staff.CreateStaff(ctx, domain.Staff{WorkspaceID: ws, FirstName: fmt.Sprintf("Person%d", i), LastName: "Test"}); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&people, "%s,9am-5pm,9am-5pm,9am-5pm,9am-5pm,9am-5pm,off,off\n", name)
	}
	for i := range 500 {
		fmt.Fprintf(&tasks, "Job number %d, Person%d Test, tomorrow\n", i, i%100)
	}
	for _, c := range []struct {
		kind, list, table string
		n                 int
		limit             time.Duration
	}{{"schedule", people.String(), "shifts", 500, 30 * time.Second}, {"tasks", tasks.String(), "tasks", 500, time.Minute}} {
		before, start := count("SELECT count(*) FROM "+c.table+" WHERE workspace_id = $1", ws), time.Now()
		send(owner, "/"+c.kind+"/import", c.list, "")
		send(owner, "/"+c.kind+"/import/commit", c.list, "")
		took := time.Since(start)
		if n := count("SELECT count(*) FROM "+c.table+" WHERE workspace_id = $1", ws) - before; n != c.n || took > c.limit {
			t.Errorf("%s: %d of %d in %v, limit %v", c.kind, n, c.n, took, c.limit)
		}
		t.Logf("%s: %d in %v", c.kind, c.n, took)
	}
}
