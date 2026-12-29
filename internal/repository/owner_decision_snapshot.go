package repository

import (
	"context"
	"crypto/sha256"
	"fmt"
	"time"

	"aumkeeper/internal/config"
	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
)

func readOwnerRecommendations(ctx context.Context, tx db, ws int) ([]domain.OwnerDecision, time.Time, error) {
	var zone, code string
	var now time.Time
	if err := tx.QueryRow(ctx, "SELECT time_zone, currency, transaction_timestamp() FROM workspaces WHERE id = $1", ws).Scan(&zone, &code, &now); err != nil {
		return nil, time.Time{}, err
	}
	loc := config.BusinessLocation(config.WithBusinessLocation(ctx, zone), config.Location())
	now = now.In(loc)
	today := config.BusinessDate(now, loc)
	monthStart := today.AddDate(0, 0, 1-today.Day())
	counts, err := readDashboardCounts(ctx, tx, ws, today)
	if err != nil {
		return nil, time.Time{}, err
	}
	business, err := readDashboardBusiness(ctx, tx, ws, today, monthStart, monthStart.AddDate(0, -1, 0), monthStart.AddDate(0, 0, -1))
	if err != nil {
		return nil, time.Time{}, err
	}
	profit, err := readProfit(ctx, tx, ws, monthStart, today)
	if err != nil {
		return nil, time.Time{}, err
	}
	shifts, err := readOpenShifts(ctx, tx, ws)
	if err != nil {
		return nil, time.Time{}, err
	}
	longShifts := 0
	for _, shift := range shifts {
		if shift.Duration(now) >= domain.LongShift {
			longShifts++
		}
	}
	expires := config.BusinessDayStart(today.AddDate(0, 0, 1), loc)
	for next := today.AddDate(0, 0, 2); expires.IsZero(); next = next.AddDate(0, 0, 1) {
		expires = config.BusinessDayStart(next, loc)
	}
	out, err := identifyByRecords(ctx, tx, ws, today, ownerRecommendations(ws, currency.For(code), today, business, counts, profit, longShifts))
	return out, expires, err
}

func ownerRecommendations(ws int, cur currency.Currency, today time.Time, b DashboardBusiness, counts DashboardCounts, profit ProfitSnapshot, longShifts int) []domain.OwnerDecision {
	var out []domain.OwnerDecision
	add := func(kind, summary string) {
		// An approval belongs to the facts displayed in the form. A material
		// change produces a different ID, even during the same business day.
		digest := sha256.Sum256([]byte(summary))
		id := fmt.Sprintf("%s-%s-%x", kind, today.Format("2006-01-02"), digest[:12])
		out = append(out, domain.OwnerDecision{WorkspaceID: ws, ID: id, Kind: kind, Summary: summary})
	}
	if b.OverdueCount > 0 {
		add("receivables", fmt.Sprintf("%d overdue invoices have %s outstanding. Review which customers to follow up with.", b.OverdueCount, cur.PlainAmount(b.Overdue)))
	}
	if b.Restock > 0 {
		add("inventory", fmt.Sprintf("%d products are out of stock or at their reorder level. Check stock before replenishing.", b.Restock))
	}
	if profit.MissingOrders > 0 || profit.MissingReversals > 0 {
		add("cost-coverage", fmt.Sprintf("Historical costs are missing from %d of %d fulfilled sales and %d reversals. Review cost coverage before relying on gross profit.", profit.MissingOrders, profit.TotalOrders, profit.MissingReversals))
	} else if gross, ok := profit.GrossProfit(); ok && gross < 0 {
		say := fmt.Sprintf("Month-to-date gross loss is %s. Review prices and costs.", cur.Plain(-gross))
		if profit.EstimatedCostCents != 0 {
			say = fmt.Sprintf("Month-to-date gross loss is about %s. It includes %s of food cost you estimated, not what you paid. Review prices and estimates.",
				cur.Plain(-gross), cur.Plain(profit.EstimatedCostCents))
		}
		if profit.UncountedCostCents != 0 {
			say += fmt.Sprintf(" It includes %s for ingredients your sales used beyond your stock count.", cur.Plain(profit.UncountedCostCents))
		}
		add("gross-loss", say)
	}
	if counts.OverdueTasks > 0 {
		add("workforce-tasks", fmt.Sprintf("%d staff tasks are overdue. Review their assignments and due dates.", counts.OverdueTasks))
	}
	if longShifts > 0 {
		add("workforce-shifts", fmt.Sprintf("%d shifts have been open for at least 12 hours. Verify clock-out times.", longShifts))
	}
	return out
}
