package services

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"aumkeeper/internal/config"
	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

var (
	plainAmount   = regexp.MustCompile(`^[0-9]+(?:\.[0-9]{1,2})?$`)
	groupedAmount = regexp.MustCompile(`^[0-9]{1,3}(?:,[0-9]{2,3})*,[0-9]{3}(?:\.[0-9]{1,2})?$`)
)

// listAmount reads money in the business's own currency. Anything that could
// be read two ways is refused with a reason: an expense goes into the books.
func listAmount(s string, cur currency.Currency) (cents int64, problem string) {
	v := strings.TrimSpace(s)
	sym := strings.TrimSpace(cur.Symbol)
	for _, mark := range []string{cur.Code, sym} {
		if mark == "" {
			continue
		}
		if len(v) > len(mark) && strings.EqualFold(v[:len(mark)], mark) {
			v = strings.TrimSpace(v[len(mark):])
		} else if len(v) > len(mark) && strings.EqualFold(v[len(v)-len(mark):], mark) {
			v = strings.TrimSpace(v[:len(v)-len(mark)])
		}
	}
	switch {
	case v == "":
		return 0, "Enter the amount."
	case strings.HasPrefix(v, "-") || strings.HasPrefix(v, "−") || strings.HasPrefix(v, "("):
		return 0, "The amount is below zero. Write what you paid as a plain amount. A refund is not an expense."
	case groupedAmount.MatchString(v):
		v = strings.ReplaceAll(v, ",", "")
	case !plainAmount.MatchString(v):
		return 0, "The amount can't be read. Write it in " + cur.Code + ", such as 1234.50."
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil || f <= 0 || f > maxAmount {
		return 0, "Enter an amount greater than 0, such as 120.50."
	}
	return domain.Cents(f), ""
}

// listExpenseKey is an expense's one-time key. n tells apart two lines of one
// list that are alike, such as two parking tickets of 5.00 on one day.
func listExpenseKey(e domain.LedgerEntry, n int) string {
	h := sha256.Sum256(fmt.Appendf(nil, "%s|%d|%q|%q|%d", e.Date.Format(time.DateOnly), domain.Cents(e.Amount), nameKey(e.Category), nameKey(e.Description), n))
	return "list-" + hex.EncodeToString(h[:])[:40]
}

// planExpenses turns lines into ledger expenses, the same as Add entry with
// Expense chosen. Income is refused: sales come from AumKeeper's own orders
// and invoices, and another register's never enter the books (#1677).
func (s *ListImportService) planExpenses(ctx context.Context, workspaceID int, plan *ListPlan, recs []listRec) error {
	closed, err := s.closedNote(ctx, workspaceID)
	if err != nil {
		return err
	}
	_, used, err := s.Ledger.Categories(ctx, workspaceID)
	if err != nil {
		return err
	}
	category := map[string]string{}
	for _, c := range used {
		category[nameKey(c)] = c
	}
	country := config.BusinessCountry(ctx)
	seen := map[string]int{}
	var entries []domain.LedgerEntry
	var keys []string

	for _, rec := range recs {
		row := ListRow{Line: rec.line, Outcome: ListAdd, cells: [][]string{rec.cells}}
		problem := ""
		fail := func(msg string) {
			if problem == "" {
				problem = msg
			}
		}
		var date, amount, cat, vendor, about string
		if rec.cols != nil {
			date, amount, cat, vendor, about = rec.get("date"), rec.get("amount"), rec.get("category"), rec.get("vendor"), rec.get("about")
			if n := rec.get("notes"); n != "" {
				about = strings.TrimSpace(strings.TrimSpace(about+" ") + " " + n)
			}
			switch k := nameKey(rec.get("type")); k {
			case "", "expense", "expenses", "debit", "purchase", "payment", "withdrawal", "bill":
			default:
				fail("This page adds expenses only, and this line is marked " + rec.get("type") + ".")
			}
		} else {
			// Date, amount and words, in any order.
			for _, v := range rec.cells {
				if v == "" {
					continue
				}
				if date == "" && digits(v) != "" {
					if _, ok, _ := listDate(v, plan.Day, country); ok {
						date = v
						continue
					}
				}
				if k := nameKey(v); date == "" && (k == "today" || k == "yesterday") {
					date = v
					continue
				}
				if _, bad := listAmount(v, plan.Currency); amount == "" && (bad == "" || digits(v) != "" && strings.Trim(v, "0123456789.,-−()$ ") == "") {
					amount = v
					continue
				}
				if cat == "" && category[nameKey(v)] != "" {
					cat = v
					continue
				}
				about = strings.TrimPrefix(about+", "+v, ", ")
			}
		}

		e := domain.LedgerEntry{WorkspaceID: workspaceID, Kind: domain.LedgerExpense}
		switch k := nameKey(date); {
		case k == "":
			fail("Enter the date you paid.")
		case k == "yesterday":
			e.Date = plan.Day.AddDate(0, 0, -1)
		default:
			d, ok, bad := listDate(date, plan.Day, country)
			switch {
			case bad != "":
				fail(bad)
			case !ok || digits(date) == "" && k != "today":
				fail("The date can't be read. Write it such as 2026-12-31.")
			case k != "today" && !dayHasYear(date, plan.Day, country):
				fail("Write the year of this date too, such as 2026-12-31.")
			case d.After(plan.Day):
				fail("This date has not come yet. Add the expense once it is paid.")
			default:
				e.Date = d
				if msg := closed(d); msg != "" {
					fail(msg)
				}
			}
		}
		cents, bad := listAmount(amount, plan.Currency)
		if bad != "" {
			fail(bad)
		}
		e.Amount = domain.Dollars(cents)
		e.Category = strings.Join(strings.Fields(cat), " ")
		if known := category[nameKey(cat)]; known != "" {
			e.Category = known
		} else if e.Category == "" {
			e.Category = "Other"
			row.Notes = append(row.Notes, "No category, so it goes under Other.")
		} else {
			row.Notes = append(row.Notes, e.Category+" is a new category.")
			if len(e.Category) > 60 {
				fail("Keep the category under 60 characters.")
			}
		}
		e.Description = strings.Trim(vendor+" – "+about, " –")
		if utf8.RuneCountInString(e.Description) > 500 {
			fail("Keep the description under 500 characters.")
		}
		switch k := nameKey(e.Category); {
		case strings.Contains(k, "payroll") || strings.Contains(k, "wages") || strings.Contains(k, "salar"):
			row.Notes = append(row.Notes, "Pay runs you mark as paid are in the books already. Leave this out if it is one of them.")
		case k == "sales" || k == "income" || k == "deposit":
			fail("This page adds expenses only, not sales or income.")
		}

		row.Name = e.Description
		if row.Name == "" {
			row.Name = e.Category
		}
		if !e.Date.IsZero() {
			row.Details = append(row.Details, e.Date.Format("Jan 2, 2006"))
		}
		row.Details = append(row.Details, e.Category)
		if cents > 0 {
			row.Total, row.HasTotal = cents, true
		}
		if problem != "" {
			row.Outcome, row.Reason = ListFix, problem
		} else {
			k := listExpenseKey(e, 0)
			if n := seen[k]; n > 0 {
				row.Notes = append(row.Notes, "The same as an earlier line. It is added as a second expense; remove the line if it is the same one.")
			}
			e.RequestKey = listExpenseKey(e, seen[k])
			seen[k]++
			row.entry = e
		}
		entries, keys = append(entries, e), append(keys, e.RequestKey)
		plan.Rows = append(plan.Rows, row)
	}

	saved, err := s.Repo.SavedExpenses(ctx, workspaceID, keys, entries)
	if err != nil {
		return err
	}
	for i := range plan.Rows {
		row := &plan.Rows[i]
		if row.Outcome != ListAdd {
			continue
		}
		switch {
		case saved.Keys[row.entry.RequestKey]:
			row.Outcome, row.Reason = ListSkip, "This expense was already added from a list."
		case saved.Alike[repository.ExpenseDay(row.entry)]:
			row.Notes = append(row.Notes, "Your ledger already has an expense of this amount on this day. Check that it isn't the same one.")
		}
	}
	return nil
}

func init() {
	listHeadings[ListExpenses] = map[string]string{
		"date": "date", "paid on": "date", "date paid": "date", "payment date": "date", "transaction date": "date", "expense date": "date", "posting date": "date",
		"amount": "amount", "total": "amount", "cost": "amount", "paid": "amount", "amount paid": "amount", "debit": "amount",
		"category": "category", "expense category": "category", "account": "category", "expense type": "category",
		"vendor": "vendor", "payee": "vendor", "supplier": "vendor", "paid to": "vendor", "merchant": "vendor", "store": "vendor",
		"description": "about", "details": "about", "item": "about", "expense": "about", "memo": "about", "what for": "about",
		"notes": "notes", "note": "notes", "type": "type", "kind": "type", "transaction type": "type",
	}
}
