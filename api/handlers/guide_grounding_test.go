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
	if _, err := pool.Exec(ctx, `INSERT INTO products (workspace_id, sku, name, price, track_stock) VALUES ($1,$2,'Alpha soup',8,FALSE)`,
		a.ws.ID, fmt.Sprintf("S%d", tag)); err != nil {
		t.Fatal(err)
	}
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
		for _, f := range g.Facts(ctx, acct) {
			lines = append(lines, "["+f.Source+"] "+f.Text)
		}
		return strings.Join(lines, "\n")
	}
	wsA := a.ws
	owner := render(domain.Account{User: a.owner, Workspace: &wsA, Role: domain.RoleOwner})
	member := render(domain.Account{User: a.member, Workspace: &wsA, Role: domain.RoleMember})

	for _, want := range []string{"[Product: Alpha beans] Price $12.50; 4 in stock", "[Product: Alpha soup] Price $8.00; made to order, so stock is not tracked", "Alpha closes early on Sundays", "[Memory #", "[Sales report, 2026-12-12 to 2026-12-18] Net sales $0.00 from 0 completed orders"} {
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
	if got := g.Facts(ctx, domain.Account{StoreStaffID: 3, User: a.owner, Workspace: &wsA, Role: domain.RoleMember}); got != nil {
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
		facts := g.Facts(context.Background(), domain.Account{Workspace: &domain.Workspace{ID: 1, Currency: code}})
		if len(facts) != 1 || !strings.HasPrefix(facts[0].Text, want) {
			t.Errorf("%s: %+v", code, facts)
		}
	}
}
