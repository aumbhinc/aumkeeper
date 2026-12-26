package services

import (
	"context"
	"errors"
	"testing"
	"time"

	"aumkeeper/internal/domain"
)

type fakeLedgerRepo struct {
	created []domain.LedgerEntry
	entries []domain.LedgerEntry
	used    []string
}

func (f *fakeLedgerRepo) Create(_ context.Context, e domain.LedgerEntry, _ int) (domain.LedgerEntry, error) {
	e.ID = len(f.created) + 1
	f.created = append(f.created, e)
	return e, nil
}
func (f *fakeLedgerRepo) List(context.Context, int, time.Time, time.Time) ([]domain.LedgerEntry, error) {
	return f.entries, nil
}
func (f *fakeLedgerRepo) SellsFood(context.Context, int) (bool, error) { return false, nil }
func (f *fakeLedgerRepo) Delete(context.Context, int, int) error       { return nil }
func (f *fakeLedgerRepo) Categories(context.Context, int) ([]string, []string, error) {
	return nil, f.used, nil
}

func TestAddLedgerEntryValidation(t *testing.T) {
	day := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
	valid := func() domain.LedgerEntry {
		return domain.LedgerEntry{WorkspaceID: 1, Kind: "expense", Date: day, Category: " Rent ", Amount: 1200.004}
	}
	cases := map[string]struct {
		mutate func(*domain.LedgerEntry)
		field  string
	}{
		"kind":        {func(e *domain.LedgerEntry) { e.Kind = "transfer" }, "kind"},
		"no date":     {func(e *domain.LedgerEntry) { e.Date = time.Time{} }, "date"},
		"far future":  {func(e *domain.LedgerEntry) { e.Date = day.AddDate(2, 0, 0) }, "date"},
		"no category": {func(e *domain.LedgerEntry) { e.Category = "  " }, "category"},
		"zero":        {func(e *domain.LedgerEntry) { e.Amount = 0 }, "amount"},
		"negative":    {func(e *domain.LedgerEntry) { e.Amount = -5 }, "amount"},
		"rounds to 0": {func(e *domain.LedgerEntry) { e.Amount = 0.004 }, "amount"},
		"too large":   {func(e *domain.LedgerEntry) { e.Amount = 1e13 }, "amount"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			e := valid()
			tc.mutate(&e)
			repo := &fakeLedgerRepo{}
			svc := NewLedgerService(repo, nil)
			svc.now = func() time.Time { return day }
			_, err := svc.AddEntry(context.Background(), e, 1)
			var fe *FieldError
			if !errors.As(err, &fe) || fe.Field != tc.field {
				t.Fatalf("want error on %q, got %v", tc.field, err)
			}
			if len(repo.created) != 0 {
				t.Fatal("invalid entry must not be saved")
			}
		})
	}

	repo := &fakeLedgerRepo{}
	got, err := NewLedgerService(repo, nil).AddEntry(context.Background(), valid(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if got.Category != "Rent" || got.Amount != 1200 {
		t.Fatalf("not normalised: %+v", got)
	}
}

func TestLedgerTotals(t *testing.T) {
	repo := &fakeLedgerRepo{entries: []domain.LedgerEntry{
		{Kind: "income", Category: "Sales", Amount: 0.1},
		{Kind: "income", Category: "Sales", Amount: 0.2},
		{Kind: "income", Category: "Services", Amount: 50},
		{Kind: "expense", Category: "Rent", Amount: 30},
		{Kind: "expense", Category: "Fees", Amount: 30},
		{Kind: "expense", Category: "Utilities", Amount: 45.5},
	}}
	day := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
	sum, err := NewLedgerService(repo, nil).Ledger(context.Background(), 1, day, day)
	if err != nil {
		t.Fatal(err)
	}
	if sum.Income != 50.3 || sum.Expenses != 105.5 || sum.Net() != -55.2 {
		t.Fatalf("totals: income=%v expenses=%v net=%v", sum.Income, sum.Expenses, sum.Net())
	}
	if sum.IncomeByCategory[0] != (CategoryTotal{"Services", 50}) || sum.IncomeByCategory[1] != (CategoryTotal{"Sales", 0.3}) {
		t.Fatalf("income by category: %+v", sum.IncomeByCategory)
	}
	// Ties are ordered by name.
	if sum.ExpenseByCategory[0].Category != "Utilities" || sum.ExpenseByCategory[1].Category != "Fees" || sum.ExpenseByCategory[2].Category != "Rent" {
		t.Fatalf("expense by category: %+v", sum.ExpenseByCategory)
	}
	if _, err := NewLedgerService(repo, nil).Ledger(context.Background(), 1, day, day.AddDate(0, 0, -1)); !errors.Is(err, ErrReportRange) {
		t.Fatalf("backwards range: %v", err)
	}
}

func TestLedgerCategoriesMerge(t *testing.T) {
	_, expense, err := NewLedgerService(&fakeLedgerRepo{used: []string{"rent", "Insurance"}}, nil).Categories(context.Background(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(expense) != len(DefaultExpenseCategories)+1 || expense[len(expense)-1] != "Insurance" {
		t.Fatalf("categories: %v", expense)
	}
}
