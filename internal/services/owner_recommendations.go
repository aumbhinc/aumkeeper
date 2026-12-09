package services

import (
	"context"
	"fmt"
	"log"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

func ownerRecommendations(ws int, o Overview) []domain.OwnerDecision {
	var out []domain.OwnerDecision
	add := func(kind, summary string) {
		out = append(out, domain.OwnerDecision{WorkspaceID: ws, ID: kind + "-" + o.Now.Format("2006-01-02"), Kind: kind, Summary: summary})
	}
	if o.Money && !o.MoneyFailed {
		b := o.Business
		if b.OverdueCount > 0 {
			add("receivables", fmt.Sprintf("Review %d overdue invoices totaling $%.2f.", b.OverdueCount, b.Overdue))
		}
		if b.Restock > 0 {
			add("inventory", fmt.Sprintf("Review replenishment for %d products.", b.Restock))
		}
		if p := o.Profit; p != nil {
			if p.MissingReversals > 0 {
				add("cost-coverage", fmt.Sprintf("Review missing historical costs for %d sales and %d reversals before using gross profit.", p.MissingOrders, p.MissingReversals))
			} else if p.MissingOrders > 0 {
				add("cost-coverage", fmt.Sprintf("%d of %d fulfilled orders lack cost data; review before using gross profit.", p.MissingOrders, p.TotalOrders))
			} else if gross, ok := p.GrossProfit(); ok && gross < 0 {
				add("gross-loss", fmt.Sprintf("Month-to-date gross loss is $%.2f; review prices and costs.", -float64(gross)/100))
			}
		}
	}
	if o.Counts.OverdueTasks > 0 {
		add("workforce-tasks", fmt.Sprintf("Review %d overdue staff tasks.", o.Counts.OverdueTasks))
	}
	if !o.ClockFailed && o.LongShifts > 0 {
		add("workforce-shifts", fmt.Sprintf("Review %d unusually long shifts.", o.LongShifts))
	}
	return out
}

// RunOwnerRecommendations stops when the application context is cancelled.
// Stable daily keys deduplicate inserts across application instances.
func RunOwnerRecommendations(ctx context.Context, svc *DashboardService, store *repository.OwnerDecisionRepository) {
	ticker := time.NewTicker(15 * time.Minute)
	defer ticker.Stop()
	for {
		if ctx.Err() != nil {
			return
		}
		ids, err := store.WorkspaceIDs(ctx)
		if err != nil {
			log.Printf("owner recommendation workspace scan: %v", err)
		}
		for _, ws := range ids {
			runCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			o, err := svc.Overview(runCtx, ws, true)
			if err == nil {
				for _, d := range ownerRecommendations(ws, o) {
					if err = store.Create(runCtx, d); err != nil {
						break
					}
				}
			}
			cancel()
			if err != nil {
				log.Printf("owner recommendations workspace %d: %v", ws, err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
