package handlers

import (
	"context"
	"fmt"
	"log"
	"math"
	"strconv"
	"time"

	"aumkeeper/internal/assistant"
	aummemory "aumkeeper/internal/aum/memory"
	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
)

// GuideGrounder reads the records Ask Aum may use for one signed-in
// question (#902): the business memory the person may see, products with
// price and stock, and for owners and admins the last seven days of sales.
// Every query is scoped to the session's workspace (and, for memory, the
// person); nothing comes from the request body. A source that fails is
// left out, so the answer is never blocked by it.
type GuideGrounder struct {
	Memory   *aummemory.Store
	Products interface {
		ListProducts(ctx context.Context, workspaceID int) ([]domain.Product, error)
	}
	Profits assistant.ProfitReader
	Now     func() time.Time
}

// Limits on what one question carries, so the prompt stays small.
const (
	groundMemories = 15
	groundProducts = 40
	groundSalesDay = 7
)

func (g *GuideGrounder) now() time.Time {
	if g.Now != nil {
		return g.Now()
	}
	return time.Now()
}

// Facts returns the records for acct's workspace, each with its source.
func (g *GuideGrounder) Facts(ctx context.Context, acct domain.Account) []assistant.ContextFact {
	if g == nil || acct.Workspace == nil || acct.Workspace.ID == 0 || acct.IsStore() {
		return nil
	}
	ws, now := acct.Workspace.ID, g.now()
	money := currency.For(acct.Workspace.Currency)
	var facts []assistant.ContextFact
	if g.Memory != nil && acct.User.ID != 0 {
		ms, err := g.Memory.Retrieve(ctx, aummemory.Actor{WorkspaceID: ws, UserID: acct.User.ID}, groundMemories, now)
		if err != nil {
			log.Printf("⚠️ guide grounding: memory (workspace %d): %v", ws, err)
		}
		for _, m := range ms {
			scope := ""
			if m.Private() {
				scope = ", private to you"
			}
			facts = append(facts, assistant.ContextFact{
				Source: "Memory #" + strconv.FormatInt(m.ID, 10),
				Text:   fmt.Sprintf("%s (%s, recorded %s%s)", m.Content, m.Kind, m.CreatedAt.UTC().Format(time.DateOnly), scope),
			})
		}
	}
	if g.Products != nil {
		ps, err := g.Products.ListProducts(ctx, ws)
		if err != nil {
			log.Printf("⚠️ guide grounding: products (workspace %d): %v", ws, err)
		}
		n := 0
		for _, p := range ps {
			if p.WorkspaceID != ws || p.Status != domain.ProductStatusActive {
				continue
			}
			if n == groundProducts {
				facts = append(facts, assistant.ContextFact{Source: "Products page",
					Text: fmt.Sprintf("Only the first %d products are listed here; the Products page has them all.", groundProducts)})
				break
			}
			n++
			text := fmt.Sprintf("Price %s; %d in stock", money.Cents(int64(math.Round(p.Price*100))), p.StockQuantity)
			if p.MadeToOrder {
				text = fmt.Sprintf("Price %s; made to order, so stock is not tracked", money.Cents(int64(math.Round(p.Price*100))))
			} else if p.NotCounted {
				text = fmt.Sprintf("Price %s; stock not counted yet", money.Cents(int64(math.Round(p.Price*100))))
			}
			if p.OnReorderList() {
				text += "; on the reorder list"
			}
			facts = append(facts, assistant.ContextFact{Source: "Product: " + p.Name, Text: text})
		}
	}
	if g.Profits != nil && acct.CanManageTeam() {
		loc := time.UTC
		if l, err := time.LoadLocation(acct.Workspace.TimeZone); err == nil && acct.Workspace.TimeZone != "" {
			loc = l
		}
		y, m, d := now.In(loc).Date()
		last := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
		first := last.AddDate(0, 0, -(groundSalesDay - 1))
		snap, err := g.Profits.Profit(ctx, ws, first, last)
		if err != nil {
			log.Printf("⚠️ guide grounding: sales (workspace %d): %v", ws, err)
		} else {
			span := first.Format(time.DateOnly) + " to " + last.Format(time.DateOnly)
			facts = append(facts, assistant.ContextFact{Source: "Sales report, " + span,
				Text: fmt.Sprintf("Net sales %s from %d completed orders", money.Cents(snap.RevenueCents), snap.TotalOrders)})
		}
	}
	return facts
}
