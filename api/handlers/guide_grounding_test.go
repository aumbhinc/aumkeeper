package handlers

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/assistant"
	aummemory "aumkeeper/internal/aum/memory"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// Ask Aum's records come from the session's business and person only:
// another business's products and memory, a colleague's private memory and
// unconfirmed suggestions never reach the prompt, and only owners and
// admins get sales figures (#902, #907).
func TestGuideGroundingScopedToSessionPerson(t *testing.T) {
	pool, ctx := prospectPool(t)
	repos := repository.New(pool)
	accounts := repository.NewAccountRepository(repos)
	tag := time.Now().UnixNano()
	now := time.Date(2026, 12, 18, 15, 0, 0, 0, time.UTC)
	mem := aummemory.NewStore(pool)

	type biz struct {
		ws            domain.Workspace
		owner, member domain.User
	}
	mk := func(name string) biz {
		owner, err := accounts.UpsertUser(ctx, fmt.Sprintf("owner-%d@%s.example", tag, name))
		if err != nil {
			t.Fatal(err)
		}
		ws, err := accounts.CreateWorkspace(ctx, owner.ID, "Owner", domain.Workspace{Name: fmt.Sprintf("%s %d", name, tag), TimeZone: "America/Chicago"})
		if err != nil {
			t.Fatal(err)
		}
		member, err := accounts.UpsertUser(ctx, fmt.Sprintf("member-%d@%s.example", tag, name))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO workspace_members (workspace_id, user_id, role) VALUES ($1,$2,'member')`, ws.ID, member.ID); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = pool.Exec(ctx, `DELETE FROM workspaces WHERE id=$1`, ws.ID) })
		return biz{ws: ws, owner: owner, member: member}
	}
	a, b := mk("alpha"), mk("bravo")
	product := func(ws int, name string) {
		if _, err := pool.Exec(ctx, `INSERT INTO products (workspace_id, sku, name, category, price, stock_quantity) VALUES ($1,$2,$3,'Coffee',12.5,4)`,
			ws, fmt.Sprintf("G%d-%d", tag, ws), name); err != nil {
			t.Fatal(err)
		}
	}
	product(a.ws.ID, "Alpha beans")
	product(b.ws.ID, "Bravo secret blend")
	remember := func(ws, user int, n aummemory.New) {
		if _, err := mem.Remember(ctx, aummemory.Actor{WorkspaceID: ws, UserID: user}, n, now); err != nil {
			t.Fatal(err)
		}
	}
	remember(a.ws.ID, a.owner.ID, aummemory.New{Kind: aummemory.KindPolicy, Content: "Alpha closes early on Sundays", Source: aummemory.SourcePerson})
	remember(a.ws.ID, a.member.ID, aummemory.New{Kind: aummemory.KindPreference, Content: "Member private note", Private: true, Source: aummemory.SourcePerson})
	remember(a.ws.ID, a.owner.ID, aummemory.New{Kind: aummemory.KindPolicy, Content: "Unconfirmed Aum suggestion", Source: aummemory.SourceAum})
	remember(b.ws.ID, b.owner.ID, aummemory.New{Kind: aummemory.KindPolicy, Content: "Bravo pricing plan", Source: aummemory.SourcePerson})

	profits, _ := repository.NewDashboardRepository(repos).(assistant.ProfitReader)
	g := &GuideGrounder{Memory: mem, Products: services.NewProductService(repository.NewProductRepository(repos)), Profits: profits, Now: func() time.Time { return now }}
	render := func(acct domain.Account) string {
		var lines []string
		for _, f := range g.Facts(ctx, acct, "how are sales?") {
			lines = append(lines, "["+f.Source+"] "+f.Text)
		}
		return strings.Join(lines, "\n")
	}
	wsA := a.ws
	owner := render(domain.Account{User: a.owner, Workspace: &wsA, Role: domain.RoleOwner})
	member := render(domain.Account{User: a.member, Workspace: &wsA, Role: domain.RoleMember})

	for _, want := range []string{"[Product: Alpha beans] Price $12.50; 4 in stock", "Alpha closes early on Sundays", "[Memory #", "[Sales report, 2026-12-12 to 2026-12-18] Net sales $0.00 from 0 completed orders"} {
		if !strings.Contains(owner, want) {
			t.Errorf("owner facts lack %q:\n%s", want, owner)
		}
	}
	for _, leak := range []string{"Bravo", "Member private note", "Unconfirmed Aum suggestion"} {
		if strings.Contains(owner, leak) {
			t.Errorf("owner facts include %q:\n%s", leak, owner)
		}
	}
	if !strings.Contains(member, "Member private note") || !strings.Contains(member, "private to you") || !strings.Contains(member, "Alpha beans") {
		t.Errorf("member facts lack their own records:\n%s", member)
	}
	if strings.Contains(member, "Sales report") || strings.Contains(member, "Bravo") {
		t.Errorf("member sees sales or another business:\n%s", member)
	}
	// A person who is not a member of the business gets no memory, even
	// with the business on the account.
	if got := render(domain.Account{User: b.owner, Workspace: &wsA, Role: domain.RoleMember}); strings.Contains(got, "Memory #") {
		t.Errorf("outsider got memory:\n%s", got)
	}
	if got := g.Facts(ctx, domain.Account{StoreStaffID: 3, User: a.owner, Workspace: &wsA, Role: domain.RoleMember}, "my tax settings"); got != nil {
		t.Errorf("store device got facts: %v", got)
	}
}

// Field drafts carry the profile only; questions carry the records.
func TestGuideHandlerGroundsQuestionsNotDrafts(t *testing.T) {
	m := new(ctxGuide)
	g := &GuideGrounder{Products: fakeProducts{{WorkspaceID: 1, Name: "Tea", Status: domain.ProductStatusActive}}}
	h := GuideHandlerWithGrounding(m, NewRateLimiter(50, time.Hour), nil, g)
	acct := &domain.Account{User: domain.User{ID: 5}, Role: domain.RoleOwner, Workspace: &domain.Workspace{ID: 1, Name: "Shop"}}
	guideAskAs(h, `{"question":"how much tea do I have?"}`, acct)
	guideAskAs(h, `{"question":"describe tea","draft":true}`, acct)
	if len(m.got) != 2 || len(m.got[0].Facts) != 1 || m.got[0].Facts[0].Source != "Product: Tea" || len(m.got[1].Facts) != 0 {
		t.Fatalf("facts: %+v", m.got)
	}
}

type fakeProducts []domain.Product

func (f fakeProducts) ListProducts(_ context.Context, _ int) ([]domain.Product, error) { return f, nil }

// A business's prices reach the model in its own currency (#1342).
func TestGuideGrounderUsesTheBusinessCurrency(t *testing.T) {
	g := &GuideGrounder{Products: fakeProducts{{WorkspaceID: 1, Name: "Tea", Price: 1500, Status: domain.ProductStatusActive}}}
	for code, want := range map[string]string{"NPR": "Price Rs 1,500.00;", "USD": "Price $1,500.00;"} {
		facts := g.Facts(context.Background(), domain.Account{Workspace: &domain.Workspace{ID: 1, Currency: code}}, "price of tea")
		if len(facts) != 1 || !strings.HasPrefix(facts[0].Text, want) {
			t.Errorf("%s: %+v", code, facts)
		}
	}
}

type fakeSettings struct {
	s     domain.FinanceSettings
	asked *int
}

func (f fakeSettings) Get(context.Context, int) (domain.FinanceSettings, error) {
	*f.asked++
	return f.s, nil
}

func (f fakeSettings) TaxCategories(context.Context, int) ([]domain.TaxCategory, error) {
	return []domain.TaxCategory{{Name: "Reduced", Kind: domain.TaxTaxable, Rate: 5, Active: true, Products: 1}, {Name: "Old", Kind: domain.TaxExempt}}, nil
}

// Aum explains the financial settings with the page's own numbers and
// findings (#1539), only to people who may change them, and only when asked.
func TestGuideExplainsBusinessSettings(t *testing.T) {
	s := domain.DefaultFinanceSettings()
	s.PurchaseTax = domain.PurchaseTaxRecoverable
	s.Country, s.Currency, s.Rate, s.Inclusive, s.NoTaxReduces, s.Registration = "NP", "NPR", 13, true, true, domain.NotRegistered
	asked := 0
	g := &GuideGrounder{Settings: fakeSettings{s, &asked}}
	ws := &domain.Workspace{ID: 1, Country: "NP", Currency: "NPR"}
	owner := domain.Account{Workspace: ws, Role: domain.RoleOwner}
	ask := func(acct domain.Account, q string) string {
		var b strings.Builder
		for _, f := range g.Facts(context.Background(), acct, q) {
			if len([]rune(f.Text)) > 300 { // where the prompt cuts a record
				t.Errorf("too long to reach Aum whole: %q", f.Text)
			}
			b.WriteString(f.Source + ": " + f.Text + "\n")
		}
		return b.String()
	}
	got := ask(owner, "Is my VAT right?")
	for _, want := range []string{"VAT: 13%, already inside prices", "Registered for it: no", "VAT on supplier bills: claimed back, not a cost.", "Tax category: Reduced: 5%, 1 product",
		"An item priced Rs 100.00: the customer pays Rs 100.00, of which Rs 11.50 is VAT, and the business keeps Rs 88.50",
		"on a sale marked as having no VAT: the customer pays Rs 88.50"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	for _, f := range s.Findings() {
		if !strings.Contains(got, f.Text) {
			t.Errorf("the page says %q and Aum isn't told", f.Text)
		}
	}
	if strings.Contains(got, "$") {
		t.Errorf("dollars in a rupee business:\n%s", got)
	}
	if strings.Contains(got, "Old") {
		t.Errorf("a retired category is mentioned:\n%s", got)
	}
	asked = 0
	for name, acct := range map[string]domain.Account{
		"admin not allowed": {Workspace: ws, Role: domain.RoleAdmin},
		"accountant":        {Workspace: ws, Role: domain.RoleAccountant},
		"member":            {Workspace: ws, Role: domain.RoleMember, FinanceAllowed: true},
	} {
		if got := ask(acct, "What is my tax rate?"); got != "" || asked != 0 {
			t.Errorf("%s is told: %q", name, got)
		}
	}
	if ask(owner, "How many teas are left?"); asked != 0 {
		t.Error("settings read for a question that isn't about them")
	}
	if got := ask(domain.Account{Workspace: ws, Role: domain.RoleAdmin, FinanceAllowed: true}, "When does my financial year start?"); !strings.Contains(got, "financial year starts on January 1") {
		t.Errorf("an allowed admin isn't told: %q", got)
	}
}
