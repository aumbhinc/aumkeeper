package aum

// reorder_list through the executor against a real database (#648): the
// canonical product service, tenant isolation, roles read from the
// database, no specialist access, and no change to stock or orders.
// Skipped without TEST_DATABASE_URL; CI sets it.

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

func TestReorderListThroughExecutor(t *testing.T) {
	f := newFixture(t, "aum_reorder")
	ctx := context.Background()
	repos := repository.New(f.pool)
	products := services.NewProductService(repository.NewProductRepository(repos))
	ex := f.executor(t, StockTools(products)...)

	add := func(s shop, sku, name string, stock, level int, cost float64, status string) domain.Product {
		t.Helper()
		p, err := products.CreateProductAs(ctx, domain.Product{WorkspaceID: s.ws, SKU: sku, Name: name, Unit: "each",
			Price: 5, Cost: cost, StockQuantity: stock, ReorderLevel: level, Status: status}, s.owner)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	// Shop A: two to restock, one fine, one paused. Its fixture tea has
	// 10 in stock and no reorder level.
	low := add(f.a, "LOW", "Honey jar", 2, 6, 3.10, domain.ProductStatusActive)
	out0 := add(f.a, "OUT", "Paper cups", 0, 0, 0, domain.ProductStatusActive)
	zero := 0
	if _, err := repository.NewProductRepository(repos).AdjustStock(ctx, f.a.ws, out0.ID, 0, &zero, domain.StockCounted, "", f.a.owner); err != nil {
		t.Fatal(err)
	}
	// Never counted, so left out and only mentioned (#1650).
	add(f.a, "NEW", "Imported mug", 0, 5, 1, domain.ProductStatusActive)
	add(f.a, "FINE", "Sugar", 40, 5, 1, domain.ProductStatusActive)
	add(f.a, "OFF", "Old stock", 0, 5, 1, domain.ProductStatusInactive)
	// Shop B: one product of its own to restock.
	bLow := add(f.b, "BLOW", "Secret blend", 1, 9, 7.77, domain.ProductStatusActive)

	list := func(a Actor, key, input string) (Result, ReorderListOutput) {
		t.Helper()
		res, err := ex.Execute(ctx, a, ToolReorderList, key, json.RawMessage(input))
		if err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		var out ReorderListOutput
		if res.Status == StatusSucceeded {
			if err := json.Unmarshal(res.Output, &out); err != nil {
				t.Fatalf("%s: output %s: %v", key, res.Output, err)
			}
		}
		return res, out
	}

	res, out := list(f.a.asOwner(), "reorder-a-0001", `{}`)
	if res.Status != StatusSucceeded || !res.Verified || res.Replayed {
		t.Fatalf("result = %+v", res)
	}
	if out.Total != 2 || len(out.Products) != 2 || out.Products[0].ProductID != out0.ID || out.Products[1].ProductID != low.ID {
		t.Fatalf("A's list = %+v", out)
	}
	if l := out.Products[1]; l.OnHand != 2 || l.ReorderLevel != 6 || l.BelowLevelBy != 4 || l.UnitCostCents == nil || *l.UnitCostCents != 310 {
		t.Errorf("honey = %+v", l)
	}
	if out.NotCounted != 1 || !strings.Contains(out.Message, "not counted yet, so left out: 1.") || strings.Contains(string(res.Output), "Imported mug") {
		t.Errorf("not counted = %d, message %q", out.NotCounted, out.Message)
	}
	// Tea and paper cups have no reorder level.
	if out.NoReorderLevel != 2 {
		t.Errorf("no reorder level = %d, want 2", out.NoReorderLevel)
	}
	if strings.Contains(string(res.Output), "Secret blend") || strings.Contains(string(res.Output), "Old stock") {
		t.Errorf("A's list shows another business's or a paused product: %s", res.Output)
	}
	if got := f.events(t, f.a.ws, res.ExecutionID); got != "started,succeeded" {
		t.Errorf("events = %s", got)
	}

	// The same key replays the stored answer; the tool does not run again.
	again, _ := list(f.a.asOwner(), "reorder-a-0001", `{}`)
	if !again.Replayed || again.ExecutionID != res.ExecutionID || string(again.Output) != string(res.Output) {
		t.Errorf("replay = %+v", again)
	}

	// B sees only B's product, and cannot read A's request.
	_, outB := list(f.b.asOwner(), "reorder-b-0001", `{}`)
	if outB.Total != 1 || outB.Products[0].ProductID != bLow.ID {
		t.Errorf("B's list = %+v", outB)
	}
	if _, err := ex.Status(ctx, f.b.asOwner(), "reorder-a-0001"); !errors.Is(err, ErrNotFound) {
		t.Errorf("B reading A's request: %v", err)
	}
	// Input cannot name another workspace: the declared type (#909)
	// refuses it before anything is stored or run.
	if bad, err := ex.Execute(ctx, f.b.asOwner(), ToolReorderList, "reorder-b-0002", json.RawMessage(`{"workspace_id":1}`)); !errors.Is(err, ErrBadInput) || bad.ExecutionID != 0 || strings.Contains(string(bad.Output), "product_id") {
		t.Errorf("workspace in input: %+v, %v", bad, err)
	}

	// A member gets the list without costs, even with a session that
	// claims to be the owner: the role comes from the database.
	pretend := Actor{WorkspaceID: f.a.ws, UserID: f.a.member.ID, Role: domain.RoleOwner}
	mres, mout := list(pretend, "reorder-a-0002", `{}`)
	if mout.Total != 2 || strings.Contains(string(mres.Output), "cost") {
		t.Errorf("member's list = %s", mres.Output)
	}

	// The owner's stored answer carries costs. A member who knows the
	// owner's key can neither replay it nor read it back.
	if _, err := ex.Execute(ctx, f.a.asMember(), ToolReorderList, "reorder-a-0001", json.RawMessage(`{}`)); !errors.Is(err, ErrKeyReused) {
		t.Errorf("member replaying the owner's key: %v", err)
	}
	if st, err := ex.Status(ctx, f.a.asMember(), "reorder-a-0001"); !errors.Is(err, ErrNotFound) || len(st.Output) != 0 {
		t.Errorf("member reading the owner's request: %+v %v", st, err)
	}

	// Someone who is not a member of A is refused, whatever they claim.
	outsider := Actor{WorkspaceID: f.a.ws, UserID: f.b.owner.ID, Role: domain.RoleOwner}
	if _, err := ex.Execute(ctx, outsider, ToolReorderList, "reorder-x-0001", json.RawMessage(`{}`)); !errors.Is(err, ErrDenied) {
		t.Errorf("B's owner in A: %v", err)
	}

	// The owner cannot grant it to a specialist, and a specialist with
	// another grant still cannot run it.
	spec, err := repository.NewAccountRepository(repos).UpsertUser(ctx, "specialist@helpers.example")
	if err != nil {
		t.Fatal(err)
	}
	clock := time.Now().Truncate(time.Second)
	ex.Now = func() time.Time { return clock }
	g := Grant{SpecialistID: spec.ID, Tools: []string{ToolReorderList}, Consent: "Look at what we need to restock.", ExpiresAt: clock.Add(24 * time.Hour)}
	if _, err := ex.GrantAccess(ctx, f.a.asOwner(), g); !errors.Is(err, ErrBadGrant) {
		t.Errorf("granting reorder_list: %v", err)
	}
	g.Tools = []string{ToolRecordSale}
	if _, err := ex.GrantAccess(ctx, f.a.asOwner(), g); err != nil {
		t.Fatal(err)
	}
	asSpec := Actor{WorkspaceID: f.a.ws, UserID: spec.ID, Role: domain.RoleOwner}
	if _, err := ex.Execute(ctx, asSpec, ToolReorderList, "reorder-s-0001", json.RawMessage(`{}`)); !errors.Is(err, ErrDenied) {
		t.Errorf("specialist ran reorder_list: %v", err)
	}

	// Reading changed nothing: no orders, no stock movement, same stock.
	if n := f.count(t, `SELECT COUNT(*) FROM orders`); n != 0 {
		t.Errorf("%d orders after read-only runs", n)
	}
	if n := f.count(t, `SELECT stock_quantity FROM products WHERE id = $1`, low.ID); n != 2 {
		t.Errorf("honey stock = %d, want 2", n)
	}
}
