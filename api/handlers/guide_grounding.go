package handlers

import (
	"context"
	"fmt"
	"log"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/assistant"
	aummemory "aumkeeper/internal/aum/memory"
	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
)

// GuideGrounder reads the records Ask Aum may use for one signed-in
// question (#902): the business memory the person may see, products with
// price and stock, for owners and admins the last seven days of sales, and for
// those who may change them the Business settings when the question is about them.
// Every query is scoped to the session's workspace (and, for memory, the
// person); nothing comes from the request body. A source that fails is
// left out, so the answer is never blocked by it.
type GuideGrounder struct {
	Memory   *aummemory.Store
	Products interface {
		ListProducts(ctx context.Context, workspaceID int) ([]domain.Product, error)
	}
	Profits  assistant.ProfitReader
	Settings interface {
		Get(ctx context.Context, workspaceID int) (domain.FinanceSettings, error)
		TaxCategories(ctx context.Context, workspaceID int) ([]domain.TaxCategory, error)
	}
	Now func() time.Time
}

// Limits on what one question carries, so the prompt stays small.
const (
	groundMemories   = 15
	groundCategories = 10
	groundProducts   = 40
	groundSalesDay   = 7
)

func (g *GuideGrounder) now() time.Time {
	if g.Now != nil {
		return g.Now()
	}
	return time.Now()
}

// aboutSettings matches questions the Business settings can help answer. The
// rest go without them, to keep the prompt small.
var aboutSettings = regexp.MustCompile(`(?i)\b(tax\w*|vat|gst|pan|exempt\w*|inclusive|registered|registration|accountants?|fiscal|financial year|year[- ]end|settings?|cost(ing)? method|moving average)\b`)

// settingsFacts puts the financial settings in words (#1539): what is saved,
// what a sale then costs, and the same findings the page shows, from the same
// code, so Aum can't say something else. It only reads.
func settingsFacts(s domain.FinanceSettings, categories []domain.TaxCategory, money currency.Currency) []assistant.ContextFact {
	const source = "Business settings"
	tax := s.Tax()
	inline, rate := tax.Inline(), "none is charged"
	if s.Rate > 0 {
		how := "added on top of prices"
		if s.Inclusive {
			how = "already inside prices"
		}
		rate = domain.FormatRate(s.Rate) + "%, " + how
	}
	registered := map[string]string{domain.Registered: "yes", domain.NotRegistered: "no"}[s.Registration]
	if registered == "" {
		registered = "not stated"
	}
	text := fmt.Sprintf("%s: %s. Registered for it: %s. The financial year starts on %s.",
		tax.Label(), rate, registered, s.YearStart())
	if s.ConfirmedAt != nil {
		text += " Last confirmed on " + s.ConfirmedAt.Format(time.DateOnly) + "."
	}
	facts := []assistant.ContextFact{{Source: source, Text: text},
		{Source: source, Text: "Stock is costed at its moving average. It is the only method AumKeeper has, so there is nothing to choose."},
		{Source: source, Text: fmt.Sprintf("%s on supplier bills: %s.", tax.Label(), strings.ToLower(settingWords(domain.FieldPurchaseTax, s.PurchaseTax)))}}
	before := len(facts)
	for _, c := range categories {
		if c.Active && len(facts) < before+groundCategories {
			facts = append(facts, assistant.ContextFact{Source: "Tax category: " + c.Name, Text: c.Tax().Treatment() + ", " + countOf(c.Products, "product")})
		}
	}
	if len(facts) == before {
		facts = append(facts, assistant.ContextFact{Source: source, Text: "Every product is taxed the same. Products with a reduced rate or none are set up on /settings/business/tax-categories."})
	}
	what := map[string]string{"discount": " with 10% off", "no_tax": " on a sale marked as having no " + inline}
	for _, e := range domain.SaleExamples(s.SaleTax) {
		facts = append(facts, assistant.ContextFact{Source: source + ", worked example", Text: fmt.Sprintf(
			"An item priced %s%s: the customer pays %s, of which %s is %s, and the business keeps %s", money.Cents(domain.ExampleCents), what[e.Kind],
			money.Cents(e.Totals.Total), money.Cents(e.Totals.Tax), inline, money.Cents(e.Totals.Total-e.Totals.Tax))})
	}
	for _, f := range s.Findings() {
		label := map[domain.Severity]string{domain.SeverityWarn: ", to check", domain.SeverityAccountant: ", ask an accountant"}[f.Severity]
		facts = append(facts, assistant.ContextFact{Source: source + label, Text: f.Text})
	}
	return facts
}

// Facts returns the records for acct's workspace that may help with question,
// each with its source.
func (g *GuideGrounder) Facts(ctx context.Context, acct domain.Account, question string) []assistant.ContextFact {
	if g == nil || acct.Workspace == nil || acct.Workspace.ID == 0 || acct.IsStore() {
		return nil
	}
	ws, now := acct.Workspace.ID, g.now()
	money := currency.For(acct.Workspace.Currency)
	var facts []assistant.ContextFact
	if g.Settings != nil && acct.CanChangeFinance() && aboutSettings.MatchString(question) {
		if s, err := g.Settings.Get(ctx, ws); err != nil {
			log.Printf("⚠️ guide grounding: business settings (workspace %d): %v", ws, err)
		} else {
			categories, err := g.Settings.TaxCategories(ctx, ws)
			if err != nil { // say nothing about the settings rather than half
				log.Printf("⚠️ guide grounding: tax categories (workspace %d): %v", ws, err)
			} else {
				facts = append(facts, settingsFacts(s, categories, money)...)
			}
		}
	}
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
