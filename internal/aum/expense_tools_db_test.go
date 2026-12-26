package aum

// expense_review on Postgres (#973): real journals in the books of two
// businesses. Skipped without TEST_DATABASE_URL; CI sets it.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"aumkeeper/internal/accounting"
	"aumkeeper/internal/assistant"
	"aumkeeper/internal/domain"
)

func TestExpenseReviewComparesMonths(t *testing.T) {
	f := newFixture(t, "aum_expense_review")
	ctx := context.Background()
	codes := map[int]map[string]int64{}
	for _, ws := range []int{f.a.ws, f.b.ws} {
		if err := accounting.SeedCatalog(ctx, f.pool, int64(ws)); err != nil {
			t.Fatal(err)
		}
		codes[ws] = map[string]int64{}
		rows, err := f.pool.Query(ctx, `SELECT code, id FROM accounting_accounts WHERE workspace_id = $1`, ws)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var code string
			var id int64
			if err := rows.Scan(&code, &id); err != nil {
				t.Fatal(err)
			}
			codes[ws][code] = id
		}
		rows.Close()
	}
	pay := func(ws int, key, code string, cents int64, day time.Time) {
		t.Helper()
		_, err := accounting.Post(ctx, f.pool, accounting.Journal{WorkspaceID: int64(ws), Date: day, SourceKey: key,
			Description: "test expense", Lines: []accounting.Line{
				{AccountID: codes[ws][code], DebitCents: cents},
				{AccountID: codes[ws]["1100"], CreditCents: cents},
			}})
		if err != nil {
			t.Fatal(err)
		}
	}
	// Shop A: rent steady at $1,000; advertising $200 a month, then $500.
	for i, m := range []time.Month{time.August, time.September, time.October, time.November} {
		day := time.Date(2026, m, 10, 0, 0, 0, 0, time.UTC)
		pay(f.a.ws, fmt.Sprintf("rent-%d", i), "6150", 100000, day)
		ads := int64(20000)
		if m == time.November {
			ads = 50000
		}
		pay(f.a.ws, fmt.Sprintf("ads-%d", i), "6210", ads, day)
	}
	// December so far is not part of the review.
	pay(f.a.ws, "ads-dec", "6210", 999900, time.Date(2026, time.December, 2, 0, 0, 0, 0, time.UTC))
	// Shop B has a huge advertising bill A must never see.
	pay(f.b.ws, "b-ads", "6210", 7777700, time.Date(2026, time.November, 5, 0, 0, 0, 0, time.UTC))

	tool := ExpenseTools(f.pool, func() time.Time { return time.Date(2026, 12, 16, 18, 0, 0, 0, time.UTC) })[0]
	run := func(a Actor, input string) (ExpenseReviewOutput, error) {
		t.Helper()
		raw, err := tool.Run(ctx, a, json.RawMessage(input))
		var out ExpenseReviewOutput
		if err == nil {
			if err := json.Unmarshal(raw, &out); err != nil {
				t.Fatal(err)
			}
		}
		return out, err
	}

	out, err := run(f.a.asOwner(), `{}`)
	if err != nil {
		t.Fatal(err)
	}
	if out.Month != "2026-11" || out.ComparedWith != "2026-08 to 2026-10" || out.TotalCents != 150000 || out.PriorAvgCents != 120000 {
		t.Errorf("summary: %+v", out)
	}
	if !slices.Equal(out.Rising, []string{"6210"}) || !slices.Equal(out.Largest, []string{"6150", "6210"}) {
		t.Errorf("rising %v, largest %v", out.Rising, out.Largest)
	}
	for _, l := range out.Accounts {
		switch l.Code {
		case "6210":
			if l.Cents != 50000 || l.PriorAvgCents != 20000 || l.ChangeCents != 30000 || l.ChangePercent == nil || *l.ChangePercent != 150 || !l.Rising || l.ShareOfTotal != 33 {
				t.Errorf("advertising: %+v", l)
			}
		case "6150":
			if l.Cents != 100000 || l.ChangeCents != 0 || l.Rising || l.ShareOfTotal != 66 {
				t.Errorf("rent: %+v", l)
			}
		default:
			t.Errorf("unexpected account %+v", l)
		}
	}

	if out.Currency != "USD" {
		t.Errorf("currency %q", out.Currency)
	}
	// $50 means nothing in rupees: there a rise counts by its share of the
	// business's own expenses (#1342). Rs 40 over Rs 20 is one, in books
	// this small.
	np := f.b.asOwner()
	np.Business = assistant.Business{Country: "NP", Currency: "NPR"}
	pay(f.b.ws, "b-oct", "6150", 2000, time.Date(2026, time.April, 5, 0, 0, 0, 0, time.UTC))
	pay(f.b.ws, "b-nov", "6150", 4000, time.Date(2026, time.May, 5, 0, 0, 0, 0, time.UTC))
	for _, c := range []struct {
		actor    Actor
		currency string
		rising   int
	}{{np, "NPR", 1}, {f.b.asOwner(), "USD", 0}} {
		out, err := run(c.actor, `{"month":"2026-05","compare_months":1}`)
		if err != nil || out.Currency != c.currency || len(out.Rising) != c.rising {
			t.Errorf("%s: %+v %v", c.currency, out, err)
		}
	}

	// One month compared, a named month.
	if out, err := run(f.a.asOwner(), `{"month":"2026-10","compare_months":1}`); err != nil || out.TotalCents != 120000 || len(out.Rising) != 0 {
		t.Errorf("October: %+v %v", out, err)
	}
	// The other business sees only its own books.
	if out, err := run(f.b.asOwner(), `{}`); err != nil || out.TotalCents != 7777700 || len(out.Accounts) != 1 {
		t.Errorf("shop B: %+v %v", out, err)
	}
	// A member, an outsider claiming owner, bad input.
	if _, err := run(f.a.asMember(), `{}`); !errors.Is(err, ErrDenied) {
		t.Errorf("member: %v", err)
	}
	outsider := Actor{WorkspaceID: f.a.ws, UserID: f.b.owner.ID, Role: domain.RoleOwner}
	if _, err := run(outsider, `{}`); !errors.Is(err, ErrDenied) {
		t.Errorf("outsider: %v", err)
	}
	var fail *Failure
	for _, bad := range []string{`{"month":"November"}`, `{"month":"2026-12"}`, `{"compare_months":13}`} {
		if _, err := run(f.a.asOwner(), bad); !errors.As(err, &fail) {
			t.Errorf("%s: %v", bad, err)
		}
	}
	if _, err := run(f.a.asOwner(), `{"workspace_id":2}`); err == nil {
		t.Error("an unknown field was accepted")
	}
	// No postings at all: an empty review that says why.
	if out, err := run(f.a.asOwner(), `{"month":"2025-01"}`); err != nil || len(out.Accounts) != 0 || out.Message == "" {
		t.Errorf("empty: %+v %v", out, err)
	}
}
