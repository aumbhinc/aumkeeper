package services

import (
	"context"
	"math"
	"sort"
	"strings"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// Suggested categories, offered alongside the workspace's own.
var (
	DefaultIncomeCategories  = []string{"Sales", "Services", "Other income"}
	DefaultExpenseCategories = []string{"Inventory", domain.FoodCategory, "Rent", "Utilities", "Supplies", "Marketing", "Fees", "Other"}
)

type LedgerService struct {
	repo repository.LedgerRepository
	loc  *time.Location
	now  func() time.Time
}

func NewLedgerService(repo repository.LedgerRepository, loc *time.Location) *LedgerService {
	if loc == nil {
		loc = time.UTC
	}
	return &LedgerService{repo: repo, loc: loc, now: time.Now}
}

// Today is the current date in the service's time zone (midnight UTC).
func (s *LedgerService) Today(ctx context.Context) time.Time {
	return config.BusinessDate(s.now(), config.BusinessLocation(ctx, s.loc))
}

// AddEntry validates and stores a manual entry. Problems are *FieldError.
func (s *LedgerService) AddEntry(ctx context.Context, e domain.LedgerEntry, createdBy int) (domain.LedgerEntry, error) {
	if e.WorkspaceID <= 0 {
		return domain.LedgerEntry{}, ErrNoWorkspace
	}
	e.Category = strings.TrimSpace(e.Category)
	e.Description = strings.TrimSpace(e.Description)
	switch {
	case e.Kind != domain.LedgerIncome && e.Kind != domain.LedgerExpense:
		return domain.LedgerEntry{}, &FieldError{"kind", "Choose income or expense."}
	case e.Date.IsZero():
		return domain.LedgerEntry{}, &FieldError{"date", "Enter a date."}
	case e.Date.After(s.Today(ctx).AddDate(1, 0, 0)):
		return domain.LedgerEntry{}, &FieldError{"date", "Enter a date within the next year."}
	case e.Category == "":
		return domain.LedgerEntry{}, &FieldError{"category", "Choose or type a category."}
	case len(e.Category) > 60:
		return domain.LedgerEntry{}, &FieldError{"category", "Keep the category under 60 characters."}
	case math.IsNaN(e.Amount) || e.Amount <= 0 || e.Amount > maxAmount:
		return domain.LedgerEntry{}, &FieldError{"amount", "Enter an amount greater than 0, such as 120.50."}
	}
	if e.PaidFrom != "" && domain.FoodAccountName(domain.FoodPayAccounts, e.PaidFrom) == "" {
		return domain.LedgerEntry{}, &FieldError{"paidFrom", "Choose what you paid from."}
	}
	e.Amount = math.Round(e.Amount*100) / 100
	if e.Amount <= 0 {
		return domain.LedgerEntry{}, &FieldError{"amount", "Enter an amount greater than 0, such as 120.50."}
	}
	return s.repo.Create(ctx, e, createdBy)
}

// LedgerSummary is a ledger period: entries and totals.
type LedgerSummary struct {
	Entries  []domain.LedgerEntry
	Income   float64
	Expenses float64
	// ByCategory totals, largest first within each kind.
	IncomeByCategory  []CategoryTotal
	ExpenseByCategory []CategoryTotal
}

// Net is income minus expenses.
func (l LedgerSummary) Net() float64 { return math.Round((l.Income-l.Expenses)*100) / 100 }

// CategoryTotal is one category's total.
type CategoryTotal struct {
	Category string
	Amount   float64
}

// Ledger returns entries and totals for [from, to] (inclusive dates).
func (s *LedgerService) Ledger(ctx context.Context, workspaceID int, from, to time.Time) (LedgerSummary, error) {
	if workspaceID <= 0 {
		return LedgerSummary{}, ErrNoWorkspace
	}
	if to.Before(from) || to.Sub(from) > (MaxReportDays-1)*24*time.Hour {
		return LedgerSummary{}, ErrReportRange
	}
	entries, err := s.repo.List(ctx, workspaceID, from, to)
	if err != nil {
		return LedgerSummary{}, err
	}
	sum := LedgerSummary{Entries: entries}
	cats := map[string]map[string]float64{domain.LedgerIncome: {}, domain.LedgerExpense: {}}
	// Sum in cents so totals are exact.
	var income, expense int64
	for _, e := range entries {
		cents := int64(math.Round(e.Amount * 100))
		if e.Kind == domain.LedgerIncome {
			income += cents
		} else {
			expense += cents
		}
		cats[e.Kind][e.Category] += float64(cents)
	}
	sum.Income, sum.Expenses = float64(income)/100, float64(expense)/100
	sum.IncomeByCategory = sortedTotals(cats[domain.LedgerIncome])
	sum.ExpenseByCategory = sortedTotals(cats[domain.LedgerExpense])
	return sum, nil
}

func sortedTotals(m map[string]float64) []CategoryTotal {
	var out []CategoryTotal
	for c, cents := range m {
		out = append(out, CategoryTotal{Category: c, Amount: cents / 100})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Amount != out[j].Amount {
			return out[i].Amount > out[j].Amount
		}
		return out[i].Category < out[j].Category
	})
	return out
}

// DeleteEntry removes a manual entry. repository.ErrNotFound otherwise.
func (s *LedgerService) DeleteEntry(ctx context.Context, workspaceID, id, by int) error {
	if workspaceID <= 0 {
		return ErrNoWorkspace
	}
	return s.repo.Delete(ctx, workspaceID, id, by)
}

// SellsFood reports whether the business has made-to-order products, and so
// buys food that no stock count covers.
func (s *LedgerService) SellsFood(ctx context.Context, workspaceID int) (bool, error) {
	if workspaceID <= 0 {
		return false, ErrNoWorkspace
	}
	return s.repo.SellsFood(ctx, workspaceID)
}

// Categories returns suggested and used categories for the add form.
func (s *LedgerService) Categories(ctx context.Context, workspaceID int) (income, expense []string, err error) {
	usedIn, usedEx, err := s.repo.Categories(ctx, workspaceID)
	if err != nil {
		return nil, nil, err
	}
	return mergeCategories(DefaultIncomeCategories, usedIn), mergeCategories(DefaultExpenseCategories, usedEx), nil
}

func mergeCategories(defaults, used []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, c := range append(append([]string{}, defaults...), used...) {
		if !seen[strings.ToLower(c)] {
			seen[strings.ToLower(c)] = true
			out = append(out, c)
		}
	}
	return out
}
