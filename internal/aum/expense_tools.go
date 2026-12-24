package aum

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
)

// ToolExpenseReview is the read-only expense comparison (#973).
const ToolExpenseReview = "expense_review"

// Limits on expense_review.
const (
	defaultCompareMonths = 3
	maxCompareMonths     = 12
	maxExpenseRows       = 40
	// An account is flagged as rising when it is at least risePercent over
	// its earlier average, and by riseCents in US dollars. In any other
	// currency $50 means nothing, so the rise must be riseShare percent of
	// the month's own expenses instead (#1342).
	risePercent = 20
	riseCents   = 5000
	riseShare   = 1
)

// ExpenseReviewInput is expense_review's input. Month "" means the last
// full month in the business's time zone; CompareMonths 0 means 3.
type ExpenseReviewInput struct {
	Month         string `json:"month"`
	CompareMonths int    `json:"compare_months"`
}

// ExpenseLine is one expense account in the review.
type ExpenseLine struct {
	Code  string `json:"code"`
	Name  string `json:"name"`
	Group string `json:"group"`
	// Cents is what the account took in the month; PriorAvgCents its
	// average over the months compared with.
	Cents         int64 `json:"cents"`
	PriorAvgCents int64 `json:"prior_avg_cents"`
	ChangeCents   int64 `json:"change_cents"`
	// ChangePercent is nil when there was nothing before to compare with.
	ChangePercent *int64 `json:"change_percent,omitempty"`
	// Rising: at least 20% over the earlier average, and by $50 (USD) or 1%
	// of the month's expenses (any other currency).
	Rising bool `json:"rising"`
	// ShareOfTotal is the account's percent of the month's expenses.
	ShareOfTotal int64 `json:"share_of_total_percent"`
}

// ExpenseReviewOutput is what expense_review returns.
type ExpenseReviewOutput struct {
	Month         string        `json:"month"`
	Currency      string        `json:"currency"` // of every amount here
	ComparedWith  string        `json:"compared_with"`
	TotalCents    int64         `json:"total_cents"`
	PriorAvgCents int64         `json:"prior_avg_cents"`
	Accounts      []ExpenseLine `json:"accounts"`
	// Rising lists the codes of accounts that rose, largest rise first;
	// Largest the three largest costs of the month. These are where to
	// look for savings; the tool does not judge which costs to cut.
	Rising  []string `json:"rising"`
	Largest []string `json:"largest"`
	Message string   `json:"message"`
}

// ExpenseTools returns expense_review over the books in pool. now is the
// clock (nil: time.Now).
//
// expense_review reads posted journals only, through
// accounting.TrialBalanceAsOf, which itself refuses anyone but an owner or
// admin of the business. It takes each expense account's activity in a
// month as the difference of its balance at the month's two ends, in the
// business's time zone, and compares it with the average of the months
// before. It changes nothing; running it again is harmless. Specialists
// cannot be granted it.
func ExpenseTools(pool *pgxpool.Pool, now func() time.Time) []Tool {
	if now == nil {
		now = time.Now
	}
	managers := func(_ context.Context, a Actor) error {
		if a.Role == domain.RoleOwner || a.Role == domain.RoleAdmin {
			return nil
		}
		return ErrDenied
	}
	return []Tool{{
		Name: ToolExpenseReview, Tier: TierRead, Rerunnable: true, Authorize: managers,
		Input: ExpenseReviewInput{},
		Run: func(ctx context.Context, a Actor, input json.RawMessage) (json.RawMessage, error) {
			var in ExpenseReviewInput
			if err := strict(input, &in); err != nil {
				return nil, err
			}
			if err := managers(ctx, a); err != nil {
				return nil, err
			}
			loc := expenseLocation(ctx, pool, a.WorkspaceID)
			out, err := reviewExpenses(ctx, pool, a, in, now().In(loc))
			if errors.Is(err, accounting.ErrNotApprover) {
				return nil, ErrDenied
			}
			if err != nil {
				return nil, err
			}
			return json.Marshal(out)
		},
	}}
}

// expenseLocation is the business's time zone, read with schedule.go's
// businessLocation, or UTC when it has none or an unusable one.
func expenseLocation(ctx context.Context, pool *pgxpool.Pool, ws int) *time.Location {
	var name string
	if err := pool.QueryRow(ctx, `SELECT time_zone FROM workspaces WHERE id = $1`, ws).Scan(&name); err != nil {
		return time.UTC
	}
	return businessLocation(name, time.UTC)
}

// monthStart parses "YYYY-MM", or gives the last full month before today.
func monthStart(month string, today time.Time) (time.Time, error) {
	if month == "" {
		first := time.Date(today.Year(), today.Month(), 1, 0, 0, 0, 0, time.UTC)
		return first.AddDate(0, -1, 0), nil
	}
	m, err := time.Parse("2006-01", month)
	if err != nil {
		return time.Time{}, &Failure{Message: "Give the month as YYYY-MM, for example 2026-11."}
	}
	if !m.Before(time.Date(today.Year(), today.Month(), 1, 0, 0, 0, 0, time.UTC)) {
		return time.Time{}, &Failure{Message: "Pick a month that has ended."}
	}
	return m, nil
}

func isExpenseGroup(g int) bool {
	return g == accounting.GroupCostOfGoods || g == accounting.GroupOperatingExpense || g == accounting.GroupOtherExpense
}

func reviewExpenses(ctx context.Context, pool *pgxpool.Pool, a Actor, in ExpenseReviewInput, today time.Time) (ExpenseReviewOutput, error) {
	if in.CompareMonths < 0 || in.CompareMonths > maxCompareMonths {
		return ExpenseReviewOutput{}, &Failure{Message: fmt.Sprintf("Compare with 1 to %d months.", maxCompareMonths)}
	}
	if in.CompareMonths == 0 {
		in.CompareMonths = defaultCompareMonths
	}
	month, err := monthStart(in.Month, today)
	if err != nil {
		return ExpenseReviewOutput{}, err
	}
	// Balances at the end of each month from the first compared month to
	// the reviewed one, and the day before the first: n+2 dates.
	first := month.AddDate(0, -in.CompareMonths, 0)
	type acct struct {
		code, name string
		group      int
	}
	accounts := map[int64]acct{}
	var net []map[int64]int64 // net debit by account at each boundary
	for i := 0; i <= in.CompareMonths+1; i++ {
		asOf := first.AddDate(0, i, 0).AddDate(0, 0, -1)
		tb, err := accounting.TrialBalanceAsOf(ctx, pool, int64(a.WorkspaceID), int64(a.UserID), asOf)
		if err != nil {
			return ExpenseReviewOutput{}, err
		}
		m := map[int64]int64{}
		for _, r := range tb.Rows {
			if !isExpenseGroup(r.Group) {
				continue
			}
			accounts[r.ID] = acct{code: r.Code, name: r.Name, group: r.Group}
			m[r.ID] = r.Debit - r.Credit
		}
		net = append(net, m)
	}
	out := ExpenseReviewOutput{
		Month:        month.Format("2006-01"),
		Currency:     currency.For(a.Business.Currency).Code,
		ComparedWith: first.Format("2006-01") + " to " + month.AddDate(0, -1, 0).Format("2006-01"),
		Accounts:     []ExpenseLine{}, Rising: []string{}, Largest: []string{},
	}
	n := len(net)
	var priorTotal int64
	for id, ac := range accounts {
		cur := net[n-1][id] - net[n-2][id]
		var prior int64
		for i := 1; i < n-1; i++ {
			prior += net[i][id] - net[i-1][id]
		}
		avg := prior / int64(in.CompareMonths)
		if cur == 0 && prior == 0 {
			continue
		}
		line := ExpenseLine{Code: ac.code, Name: ac.name, Group: accounting.GroupNames[ac.group],
			Cents: cur, PriorAvgCents: avg, ChangeCents: cur - avg}
		if avg > 0 {
			pct := (cur - avg) * 100 / avg
			line.ChangePercent = &pct
		}
		out.TotalCents += cur
		priorTotal += prior
		out.Accounts = append(out.Accounts, line)
	}
	out.PriorAvgCents = priorTotal / int64(in.CompareMonths)
	if len(out.Accounts) == 0 {
		out.Message = "No expenses are posted in the books for " + out.ComparedWith + " or " + out.Month +
			". Record bills and expenses first, then run the review again."
		return out, nil
	}
	minRise := int64(riseCents)
	if out.Currency != currency.DefaultCode {
		minRise = max(out.TotalCents*riseShare/100, 1)
	}
	for i := range out.Accounts {
		l := &out.Accounts[i]
		l.Rising = l.ChangePercent != nil && *l.ChangePercent >= risePercent && l.ChangeCents >= minRise
		if out.TotalCents > 0 {
			l.ShareOfTotal = l.Cents * 100 / out.TotalCents
		}
	}
	sort.Slice(out.Accounts, func(i, j int) bool {
		if out.Accounts[i].Cents != out.Accounts[j].Cents {
			return out.Accounts[i].Cents > out.Accounts[j].Cents
		}
		return out.Accounts[i].Code < out.Accounts[j].Code
	})
	for i, l := range out.Accounts {
		if i < 3 && l.Cents > 0 {
			out.Largest = append(out.Largest, l.Code)
		}
	}
	rising := append([]ExpenseLine(nil), out.Accounts...)
	sort.SliceStable(rising, func(i, j int) bool { return rising[i].ChangeCents > rising[j].ChangeCents })
	for _, l := range rising {
		if l.Rising {
			out.Rising = append(out.Rising, l.Code)
		}
	}
	if len(out.Accounts) > maxExpenseRows {
		out.Accounts = out.Accounts[:maxExpenseRows]
	}
	out.Message = fmt.Sprintf("%d expense accounts reviewed; %d rose against the earlier average.", len(accounts), len(out.Rising))
	return out, nil
}
