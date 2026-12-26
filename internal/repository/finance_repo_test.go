package repository

import (
	"context"
	"fmt"
	"io/fs"
	"math/rand"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"aumkeeper/internal/domain"
)

// setTestRate sets a workspace's rate as its owner, through the recorded
// path, for tests about something else.
func setTestRate(ctx context.Context, orders OrderRepository, workspaceID int, rate float64) error {
	var owner int
	if err := orders.(*orderRepository).repos.DB.QueryRow(ctx, `
		SELECT user_id FROM workspace_members WHERE workspace_id = $1 AND role = 'owner' LIMIT 1`, workspaceID).Scan(&owner); err != nil {
		return err
	}
	return orders.SetTaxRate(ctx, workspaceID, owner, rate)
}

// saveTestTax saves the tax settings alone as userID.
func saveTestTax(ctx context.Context, repos *Repositories, workspaceID, userID int, tax domain.TaxSettings) error {
	r := NewFinanceRepository(repos)
	s, err := r.Get(ctx, workspaceID)
	if err != nil {
		return err
	}
	s.TaxSettings = tax
	return r.Save(ctx, workspaceID, userID, s)
}

type changeRow struct{ who, role, field, from, to string }

func financeHistory(t *testing.T, f *taxFixture) []changeRow {
	t.Helper()
	list, err := NewFinanceRepository(f.repos).History(f.ctx, f.ws.ID, 1000)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]changeRow, len(list))
	for i, c := range list { // oldest first
		out[len(list)-1-i] = changeRow{c.Actor, c.Role, c.Field, c.Old, c.New}
	}
	return out
}

// joinMember adds a person to the fixture's business.
func (f *taxFixture) joinMember(email, role string) int {
	f.Helper()
	u, err := NewAccountRepository(f.repos).UpsertUser(f.ctx, email)
	if err != nil {
		f.Fatal(err)
	}
	if _, err := f.pool.Exec(f.ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1, $2, $3)`, f.ws.ID, u.ID, role); err != nil {
		f.Fatal(err)
	}
	return u.ID
}

// Every way to change a setting, or who may, leaves who, their role, and
// the old and new value; and that record can't be edited.
func TestFinanceHistoryRecordsEveryPath(t *testing.T) {
	f := newTaxFixture(t)
	r, team := NewFinanceRepository(f.repos), NewTeamRepository(f.repos)
	const owner = "vat-owner@example.test"
	admin := f.joinMember("admin@example.test", domain.RoleAdmin)

	before, err := r.Get(f.ctx, f.ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if want := domain.DefaultFinanceSettings(); before.Version != 0 || before.ConfirmedAt != nil || len(before.Changes(want)) != 0 {
		t.Fatalf("a business with no row reads %+v", before)
	}
	do := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	do(f.orders.SetTaxRate(f.ctx, f.ws.ID, f.actor.ID, 13)) // New sale and setup
	do(f.orders.SetTaxRate(f.ctx, f.ws.ID, f.actor.ID, 13)) // no change, no row
	s, _ := r.Get(f.ctx, f.ws.ID)
	if s.Version != 1 || s.ConfirmedAt != nil {
		t.Fatalf("after the rate alone: %+v", s)
	}
	s.Name, s.Number, s.Inclusive, s.NoTaxReduces, s.Registration, s.YearMonth, s.YearDay = "GST", "77", true, true, domain.Registered, 7, 17
	do(r.Save(f.ctx, f.ws.ID, f.actor.ID, s))
	s, _ = r.Get(f.ctx, f.ws.ID)
	if s.Version != 2 || s.ConfirmedAt == nil || s.ConfirmedBy != owner {
		t.Fatalf("after saving: %+v", s)
	}
	do(r.Save(f.ctx, f.ws.ID, f.actor.ID, s)) // confirmed again, unchanged
	do(r.SetAccess(f.ctx, f.ws.ID, f.actor.ID, admin, true))
	do(r.SetAccess(f.ctx, f.ws.ID, f.actor.ID, admin, true)) // no change
	do(f.orders.SetTaxRate(f.ctx, f.ws.ID, admin, 5))
	if s, _ = r.Get(f.ctx, f.ws.ID); s.ConfirmedAt != nil || s.ConfirmedBy != "" {
		t.Errorf("still confirmed after the rate changed: %+v", s)
	}
	do(r.SetAccess(f.ctx, f.ws.ID, f.actor.ID, admin, false))
	do(r.SetAccess(f.ctx, f.ws.ID, f.actor.ID, admin, true))
	do(team.SetMemberRole(f.ctx, f.ws.ID, f.actor.ID, admin, domain.RoleMember))
	do(team.SetMemberRole(f.ctx, f.ws.ID, f.actor.ID, admin, domain.RoleAdmin))
	if err := f.orders.SetTaxRate(f.ctx, f.ws.ID, admin, 9); err != ErrNotFound {
		t.Errorf("the permission came back with the role: %v", err)
	}
	do(r.SetAccess(f.ctx, f.ws.ID, f.actor.ID, admin, true))
	do(team.RemoveMember(f.ctx, f.ws.ID, f.actor.ID, admin))

	const no, yes = "admin@example.test: no", "admin@example.test: yes"
	allowed := func(from, to string) changeRow { return changeRow{owner, "owner", "allowed_admin", from, to} }
	want := []changeRow{
		{owner, "owner", "tax_rate", "0", "13"},
		{owner, "owner", "tax_registration", "unset", "registered"},
		{owner, "owner", "tax_name", "", "GST"},
		{owner, "owner", "tax_number", "", "77"},
		{owner, "owner", "prices_include_tax", "no", "yes"},
		{owner, "owner", "no_tax_price", "keep", "reduce"},
		{owner, "owner", "year_start", "01-01", "07-17"},
		{owner, "owner", "confirmed", "", "yes"},
		allowed(no, yes),
		{"admin@example.test", "admin", "tax_rate", "13", "5"},
		allowed(yes, no), allowed(no, yes), allowed(yes, no), allowed(no, yes), allowed(yes, no),
	}
	if got := financeHistory(t, f); !slices.Equal(got, want) {
		t.Errorf("history\n%v\nwant\n%v", got, want)
	}
	for _, q := range []string{`UPDATE business_finance_changes SET new_value = 'x'`, `DELETE FROM business_finance_changes`} {
		if _, err := f.pool.Exec(f.ctx, q); err == nil || !strings.Contains(err.Error(), "append-only") {
			t.Errorf("%s: %v", q, err)
		}
	}
}

// Who may write is decided by the database, whatever a handler believed.
func TestFinancePermissionInSQL(t *testing.T) {
	f := newTaxFixture(t)
	r := NewFinanceRepository(f.repos)
	allowed, admin := f.joinMember("allowed@example.test", domain.RoleAdmin), f.joinMember("admin@example.test", domain.RoleAdmin)
	member := f.joinMember("member@example.test", domain.RoleMember)
	other := newWorkspace(t, f.ctx, f.pool, "other@example.test")
	if err := r.SetAccess(f.ctx, f.ws.ID, f.actor.ID, allowed, true); err != nil {
		t.Fatal(err)
	}
	// A flag left on a member's row by hand gives nothing.
	if _, err := f.pool.Exec(f.ctx, `UPDATE workspace_members SET finance_settings = TRUE WHERE user_id = $1`, member); err != nil {
		t.Fatal(err)
	}
	for i, tc := range []struct {
		who string
		id  int
		ok  bool
	}{{"owner", f.actor.ID, true}, {"allowed admin", allowed, true}, {"admin", admin, false}, {"member", member, false},
		{"another business's owner", other.CreatedBy, false}, {"store session", 0, false}} {
		rate := float64(i + 1)
		want := ErrNotFound
		if tc.ok {
			want = nil
		}
		s, err := r.Get(f.ctx, f.ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		old := s.Rate
		s.Rate = rate
		if err := r.Save(f.ctx, f.ws.ID, tc.id, s); err != want {
			t.Errorf("%s saves: %v", tc.who, err)
		}
		if err := f.orders.SetTaxRate(f.ctx, f.ws.ID, tc.id, rate+0.5); err != want {
			t.Errorf("%s sets the rate: %v", tc.who, err)
		}
		if tc.ok {
			old = rate + 0.5
		}
		if s, _ = r.Get(f.ctx, f.ws.ID); s.Rate != old {
			t.Errorf("%s left the rate at %v, want %v", tc.who, s.Rate, old)
		}
		if tc.who != "owner" {
			if err := r.SetAccess(f.ctx, f.ws.ID, tc.id, admin, true); err != ErrNotFound {
				t.Errorf("%s allows someone: %v", tc.who, err)
			}
		}
	}
	// Only an admin of this business can be allowed; an owner can't be
	// changed, so can't lose access.
	for who, id := range map[string]int{"owner": f.actor.ID, "member": member, "outsider": other.CreatedBy, "nobody": 0} {
		if err := r.SetAccess(f.ctx, f.ws.ID, f.actor.ID, id, false); err != ErrNotFound {
			t.Errorf("changing the %s's access: %v", who, err)
		}
	}
	if s, _ := r.Get(f.ctx, other.ID); s.Version != 0 || s.Rate != 0 {
		t.Errorf("the other business changed: %+v", s)
	}
}

// Many people saving at once from the same page: one wins, the rest are told,
// and nothing is lost or half saved.
func TestFinanceConcurrentSaves(t *testing.T) {
	f := newTaxFixture(t)
	r := NewFinanceRepository(f.repos)
	page, err := r.Get(f.ctx, f.ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	const n = 8
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s := page
			s.Rate, s.Number = float64(i+1), fmt.Sprint(i+1)
			errs[i] = r.Save(f.ctx, f.ws.ID, f.actor.ID, s)
		}()
	}
	wg.Wait()
	won := -1
	for i, err := range errs {
		switch {
		case err == nil && won < 0:
			won = i
		case err != ErrFinanceStale:
			t.Errorf("save %d: %v", i, err)
		}
	}
	now, err := r.Get(f.ctx, f.ws.ID)
	if err != nil || won < 0 || now.Version != 1 || now.Rate != float64(won+1) || now.Number != fmt.Sprint(won+1) {
		t.Fatalf("winner %d, saved %+v, %v", won, now, err)
	}
	if h := financeHistory(t, f); len(h) != 2 {
		t.Errorf("history has %v, want the winner's two fields", h)
	}
	// The same save sent twice is one save, not an error.
	s := page
	s.Rate, s.Number = now.Rate, now.Number
	if err := r.Save(f.ctx, f.ws.ID, f.actor.ID, s); err != nil {
		t.Errorf("repeated save: %v", err)
	}
	// The rate saved from New sale also makes an open page stale.
	if err := f.orders.SetTaxRate(f.ctx, f.ws.ID, f.actor.ID, 20); err != nil {
		t.Fatal(err)
	}
	now.Number = "late"
	if err := r.Save(f.ctx, f.ws.ID, f.actor.ID, now); err != ErrFinanceStale {
		t.Errorf("save over New sale's rate: %v", err)
	}
	if s, _ := r.Get(f.ctx, f.ws.ID); s.Rate != 20 || s.Number == "late" {
		t.Errorf("a stale save got through: %+v", s)
	}
}

// What the page's examples say is what a real sale then charges and records.
func TestFinanceExamplesMatchRealSales(t *testing.T) {
	f := newTaxFixture(t)
	r := NewFinanceRepository(f.repos)
	p := f.product("ITEM", 100, 40)
	rnd := rand.New(rand.NewSource(1535))
	for range 25 {
		s, err := r.Get(f.ctx, f.ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		s.Rate, s.Inclusive, s.NoTaxReduces = float64(rnd.Intn(30001))/1000, rnd.Intn(3) > 0, rnd.Intn(2) == 0
		if err := r.Save(f.ctx, f.ws.ID, f.actor.ID, s); err != nil {
			t.Fatal(err)
		}
		for _, e := range domain.SaleExamples(s.SaleTax) {
			d := domain.Discount{}
			if e.Kind == "discount" {
				d.Percent = 10
			}
			o := f.sale(d, e.Kind == "no_tax", domain.OrderItem{ProductID: p.ID, Quantity: 1})
			if domain.Cents(o.Total) != e.Totals.Total || domain.Cents(o.Tax) != e.Totals.Tax || domain.Cents(o.TaxRemoved) != e.Totals.TaxRemoved ||
				domain.Cents(o.GivenDiscount()) != e.Totals.OrderDiscount || o.TaxInclusive != s.Inclusive {
				t.Fatalf("%+v, %s: example %+v, sale %+v", s.SaleTax, e.Kind, e.Totals, o)
			}
		}
	}
}

// A sale with no tax, both ways, through refunds of random pieces: the books,
// reports and exports agree to the paisa, and changing the choice later
// changes nothing already sold.
func TestNoTaxPriceReconciles(t *testing.T) {
	rnd := rand.New(rand.NewSource(15351))
	for _, reduce := range []bool{false, true} {
		t.Run(fmt.Sprintf("reduce=%v", reduce), func(t *testing.T) {
			f := newTaxFixture(t)
			r := NewFinanceRepository(f.repos)
			choose := func(reduce bool) {
				t.Helper()
				s, err := r.Get(f.ctx, f.ws.ID)
				if err != nil {
					t.Fatal(err)
				}
				s.Rate, s.Inclusive, s.NoTaxReduces = 13, true, reduce
				if err := r.Save(f.ctx, f.ws.ID, f.actor.ID, s); err != nil {
					t.Fatal(err)
				}
			}
			choose(reduce)
			shawl, tea := f.product("SHAWL", 113, 40), f.product("TEA", 33.33, 10)
			o := f.sale(domain.Discount{}, true, domain.OrderItem{ProductID: shawl.ID, Quantity: 1})
			if want := map[bool]float64{true: 100, false: 113}[reduce]; o.Total != want || o.Tax != 0 || o.TaxRate != 0 {
				t.Fatalf("sale with no tax: %+v, want %v", o, want)
			}
			var want books
			add := func(o domain.Order) {
				want.net += domain.Cents(o.Total)
				want.collected += domain.Cents(o.Total)
				for _, it := range o.Items {
					want.cost += int64(it.Quantity) * map[int]int64{shawl.ID: 4000, tea.ID: 1000}[it.ProductID]
				}
			}
			add(o)
			for range 6 {
				o := f.sale(domain.Discount{Percent: float64(rnd.Intn(50))}, true,
					domain.OrderItem{ProductID: shawl.ID, Quantity: 1 + rnd.Intn(3), LineDiscount: domain.Discount{Percent: float64(rnd.Intn(30))}},
					domain.OrderItem{ProductID: tea.ID, Quantity: 1 + rnd.Intn(5)})
				add(o)
				price := domain.Cents(o.Subtotal) - domain.Cents(o.GivenDiscount())
				removed := int64(0)
				if reduce {
					removed = domain.SaleTax{Rate: 13, Inclusive: true}.On(price)
				}
				if domain.Cents(o.Total) != price-removed || domain.Cents(o.TaxRemoved) != removed {
					t.Fatalf("sale %+v: price %d, removed %d", o, price, removed)
				}
				choose(!reduce) // must not reach the refunds below
				var back int64
				left := []int{o.Items[0].Quantity, o.Items[1].Quantity}
				for left[0]+left[1] > 0 {
					piece := map[int]domain.ReturnItem{}
					for i, it := range o.Items {
						if q := rnd.Intn(left[i] + 1); q > 0 {
							piece[it.ID] = domain.ReturnItem{Quantity: q, Restock: true}
							left[i] -= q
							want.cost -= int64(q) * map[int]int64{shawl.ID: 4000, tea.ID: 1000}[it.ProductID]
						}
					}
					if len(piece) == 0 {
						continue
					}
					rev := f.reverse(o, domain.SaleRefund, piece)
					if rev.TaxCents != 0 {
						t.Fatalf("a sale with no tax refunded tax: %+v", rev)
					}
					back += rev.NetCents
					if rnd.Intn(2) == 0 && len(piece) == 2 {
						break // leave some sales partly returned
					}
				}
				if left[0]+left[1] == 0 && back != domain.Cents(o.Total) {
					t.Fatalf("refunds add up to %d of %+v", back, o)
				}
				want.net, want.collected = want.net-back, want.collected-back
				choose(reduce)
			}
			f.check("no tax", want)
			again, err := f.orders.Get(f.ctx, f.ws.ID, o.ID)
			if err != nil || again.Total != o.Total || again.TaxRemoved != o.TaxRemoved {
				t.Errorf("the first sale now reads %+v, was %+v (%v)", again, o, err)
			}
		})
	}
}

// Another country's tax is another question (#1341): the change ends the old
// answer, a confirmed 0 included, and is in the history.
func TestCountryChangeClearsConfirmedTax(t *testing.T) {
	f := newTaxFixture(t)
	r, data := NewFinanceRepository(f.repos), NewWorkspaceDataStore(f.repos)
	const owner = "vat-owner@example.test"
	if _, err := f.pool.Exec(f.ctx, `UPDATE workspaces SET country = 'US', currency = 'USD' WHERE id = $1`, f.ws.ID); err != nil {
		t.Fatal(err)
	}
	admin := f.joinMember("admin@example.test", domain.RoleAdmin)
	do := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	asked := func() bool {
		t.Helper()
		ready, err := LoadStorefrontReadiness(f.ctx, f.pool, f.ws.ID)
		do(err)
		counter, err := f.orders.TaxAsked(f.ctx, f.ws.ID)
		do(err)
		if counter != ready.TaxAsked() {
			t.Errorf("New sale asks about tax: %v, the checklist: %v", counter, ready.TaxAsked())
		}
		return counter
	}
	confirm := func(rate float64, registration string) domain.FinanceSettings {
		t.Helper()
		s, err := r.Get(f.ctx, f.ws.ID)
		do(err)
		s.Rate, s.Registration = rate, registration
		do(r.Save(f.ctx, f.ws.ID, f.actor.ID, s))
		s, err = r.Get(f.ctx, f.ws.ID)
		do(err)
		if s.ConfirmedAt == nil || asked() {
			t.Fatalf("not confirmed: %+v", s)
		}
		return s
	}
	cleared := func(country string, was domain.FinanceSettings) {
		t.Helper()
		s, err := r.Get(f.ctx, f.ws.ID)
		do(err)
		if s.Country != country || s.Rate != 0 || s.Registration != domain.RegistrationUnset || s.ConfirmedAt != nil || s.Version != was.Version+1 {
			t.Errorf("after moving to %s: %+v", country, s)
		}
		if !asked() {
			t.Errorf("the checklist doesn't ask about tax in %s", country)
		}
	}

	page := confirm(8.25, domain.Registered)
	do(r.SetAccess(f.ctx, f.ws.ID, f.actor.ID, admin, true))
	if err := data.SetCountry(f.ctx, f.ws.ID, admin, "NP"); err != ErrNotFound {
		t.Errorf("an allowed admin moves the business: %v", err)
	}
	do(data.SetCountry(f.ctx, f.ws.ID, f.actor.ID, "NP"))
	do(data.SetCountry(f.ctx, f.ws.ID, f.actor.ID, "NP")) // a double tap
	cleared("NP", page)
	page.Number = "late"
	if err := r.Save(f.ctx, f.ws.ID, f.actor.ID, page); err != ErrFinanceStale {
		t.Errorf("a page from before the move saves: %v", err)
	}

	page = confirm(0, domain.NotRegistered) // 0% on purpose, there
	do(data.SetCountry(f.ctx, f.ws.ID, f.actor.ID, "US"))
	cleared("US", page)

	want := []changeRow{
		{owner, "owner", "tax_registration", "unset", "registered"},
		{owner, "owner", "tax_rate", "0", "8.25"},
		{owner, "owner", "allowed_admin", "admin@example.test: no", "admin@example.test: yes"},
		{owner, "owner", "tax_registration", "registered", "unset"},
		{owner, "owner", "tax_rate", "8.25", "0"},
		{owner, "owner", "country", "US", "NP"},
		{owner, "owner", "tax_registration", "unset", "not_registered"},
		{owner, "owner", "tax_registration", "not_registered", "unset"},
		{owner, "owner", "country", "NP", "US"},
	}
	if got := financeHistory(t, f); !slices.Equal(got, want) {
		t.Errorf("history\n%v\nwant\n%v", got, want)
	}

	// Refused once there are amounts: then the tax stays as it was too.
	page = confirm(8.25, domain.Registered)
	f.product("PIE", 10, 4)
	if err := data.SetCountry(f.ctx, f.ws.ID, f.actor.ID, "NP"); err != ErrCurrencyFixed {
		t.Errorf("moving a business with prices: %v", err)
	}
	if s, err := r.Get(f.ctx, f.ws.ID); err != nil || s.Country != "US" || s.Rate != 8.25 || s.ConfirmedAt == nil || s.Version != page.Version {
		t.Errorf("a refused move changed the tax: %+v, %v", s, err)
	}
}

// Only the recorded path writes the settings: a new query elsewhere would
// change money with no history.
func TestOnlyFinanceRepoWritesFinancialSettings(t *testing.T) {
	writes := regexp.MustCompile(`(?s)(?:UPDATE workspaces SET[^` + "`" + `]*(?:sales_tax_rate|prices_include_tax|tax_name|tax_number)\s*=|(?:INSERT INTO|UPDATE|DELETE FROM) business_finance_)`)
	n := 0
	err := filepath.WalkDir("../..", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		src, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if writes.Match(src) {
			if n++; filepath.Base(path) != "finance_repo.go" {
				t.Errorf("%s writes the financial settings", path)
			}
		}
		return nil
	})
	if err != nil || n == 0 {
		t.Errorf("found %d files that write the settings, %v", n, err)
	}
}
