package repository

import (
	"context"
	"errors"
	"testing"
	"time"

	"aumkeeper/internal/domain"
)

// Purchases outside the books are told apart by what was in force when each
// was recorded, and agree with the dates the form shows (#1540).
func TestFoodCostGapFollowsEachPurchase(t *testing.T) {
	f := newPOSFixture(t, "food-gap")
	ctx := context.Background()
	repo, ledger := NewFoodCostRepository(f.repos), NewLedgerRepository(f.repos)
	day := func(d int) time.Time { return time.Date(2026, 12, d, 0, 0, 0, 0, time.UTC) }
	choose := func(method string, d int) {
		t.Helper()
		m := domain.FoodCostMethod{Method: method, StartsOn: day(d)}
		if method == domain.FoodWhenBought {
			m.CostCode, m.PayCode, m.Accountant = "5110", "1110", "CPA"
		}
		if err := repo.SetMethod(ctx, f.ws.ID, f.actor.ID, m); err != nil {
			t.Fatal(err)
		}
	}
	buy := func(d int, amount float64, posts bool) {
		t.Helper()
		e, err := ledger.Create(ctx, domain.LedgerEntry{WorkspaceID: f.ws.ID, Date: day(d), Kind: domain.LedgerExpense, Category: domain.FoodCategory, Amount: amount}, f.actor.ID)
		if err != nil {
			t.Fatal(err)
		}
		methods, err := repo.Methods(ctx, f.ws.ID)
		if err != nil {
			t.Fatal(err)
		}
		said := false
		for _, s := range domain.FoodSpans(methods) {
			said = said || !day(d).Before(s.From) && (s.Through.IsZero() || !day(d).After(s.Through))
		}
		if e.InBooks != posts || said != posts {
			t.Errorf("Dec %d, %.2f: in the books %v, the form says %v, want %v", d, amount, e.InBooks, said, posts)
		}
	}
	buy(3, 1, false) // before any choice
	choose(domain.FoodOutside, 5)
	buy(6, 10, false)
	buy(4, 2, false) // yesterday's receipt, before the choice
	choose(domain.FoodWhenBought, 10)
	buy(11, 100, true)
	buy(7, 20, false) // dated while the accountant had it
	choose(domain.FoodOutside, 20)
	buy(12, 200, true) // a late receipt from the posting days
	buy(21, 40, false)

	got, err := repo.Costs(ctx, f.ws.ID, day(1), day(31))
	if err != nil {
		t.Fatal(err)
	}
	if got.Bought != 373_00 || got.Posted != 300_00 || got.Outside != 3 || got.OutsideCents != 70_00 || got.Unchosen != 2 || got.UnchosenCents != 3_00 || got.Method.Method != domain.FoodOutside {
		t.Errorf("December: %+v", got)
	}
	// A period that ended while purchases were posted isn't told about today.
	if got, err = repo.Costs(ctx, f.ws.ID, day(10), day(15)); err != nil || got.Method.Method != domain.FoodWhenBought || got.Posted != 300_00 || got.Outside+got.Unchosen != 0 {
		t.Errorf("Dec 10 to 15: %+v %v", got, err)
	}
	// An archived account says so, and saves nothing.
	if _, err := f.pool.Exec(ctx, `UPDATE accounting_accounts SET active = FALSE WHERE workspace_id = $1 AND code = '5110'`, f.ws.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Create(ctx, domain.LedgerEntry{WorkspaceID: f.ws.ID, Date: day(12), Kind: domain.LedgerExpense, Category: domain.FoodCategory, Amount: 5}, f.actor.ID); !errors.Is(err, ErrFoodAccount) {
		t.Errorf("an archived account: %v", err)
	}
	if got, err = repo.Costs(ctx, f.ws.ID, day(1), day(31)); err != nil || got.Bought != 373_00 {
		t.Errorf("a refused purchase was kept: %+v %v", got, err)
	}
}
