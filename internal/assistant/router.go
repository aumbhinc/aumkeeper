package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"aumkeeper/internal/aispend"
	"aumkeeper/internal/config"
	"aumkeeper/internal/domain"
)

// Router validates commands, asks the Interpreter what they mean, checks
// the answer and the actor's permissions, and returns a draft or a query.
// It never writes.
type Router struct {
	Model   Interpreter
	Catalog Catalog
	// Profits answers profit questions (#568). Nil leaves them as queries.
	Profits ProfitReader
	// Timeout bounds the model call. Zero means DefaultTimeout.
	Timeout time.Duration
	// Location is the shop's time zone when the request context has none.
	Location *time.Location
	// Now is the clock; nil means time.Now.
	Now func() time.Time

	// propose makes Route hand back a ToolCall for the invoice and profit
	// intents instead of running them (see RouteProposal).
	propose bool
}

// DefaultTimeout is how long the router waits for the model.
const DefaultTimeout = 20 * time.Second

// Limits on what a model answer may propose.
const (
	maxSaleLines    = 50
	maxSaleQuantity = 10000
	maxInvoiceLines = 200
	maxInvoiceQty   = 100000
	maxUnitCost     = 1e6
	maxTextRunes    = 200
	maxChoices      = 5
)

// Messages the owner sees. Model text is only shown for clarifying
// questions; everything else is our own wording.
const (
	msgEmpty       = "Tell me what to do, for example “Sell 2 coffee beans for cash” or “What was my gross profit today?”"
	msgTooLong     = "That is too long. Keep a command under 500 characters, and invoices under 20,000."
	msgTimeout     = "That took too long. Your words are still here; try again."
	msgUnavailable = "The assistant is not available right now. Try again in a moment."
	msgGarbled     = "I could not make sense of that. Try saying it another way."
	msgUnsupported = "I can start a sale, read a supplier invoice, or tell you your gross profit. Try one of those."
	msgDeniedCost  = "Only owners and admins can see costs and profit or enter supplier invoices."
	msgDenied      = "Your account cannot do that here."
)

// Route handles one command for actor. It always returns a Result: every
// failure is reported in it, never as a Go error, and no outcome has side
// effects.
func (rt *Router) Route(ctx context.Context, actor Actor, cmd Command) Result {
	text := strings.TrimSpace(cmd.Text)
	invoice := strings.TrimSpace(cmd.InvoiceText)
	if text == "" && invoice == "" {
		return Result{Kind: KindClarify, Message: msgEmpty}
	}
	if utf8.RuneCountInString(text) > MaxCommandRunes || utf8.RuneCountInString(invoice) > MaxInvoiceRunes {
		return Result{Kind: KindError, Message: msgTooLong}
	}
	if actor.WorkspaceID == 0 || !actor.recordsSales() {
		return Result{Kind: KindDenied, Message: msgDenied}
	}
	if invoice != "" && !actor.seesCost() {
		// Don't even send invoice costs to the model for someone who
		// may not see them.
		return Result{Kind: KindDenied, Message: msgDeniedCost}
	}

	loc := config.BusinessLocation(ctx, rt.Location)
	now := rt.now()
	// A plain gross profit question needs no model (#1473).
	if period, ok := plainProfitQuestion(text); ok && invoice == "" {
		return rt.grossProfit(ctx, actor, period, now, loc)
	}
	timeout := rt.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	mctx, cancel := context.WithTimeout(ctx, timeout)
	raw, err := rt.Model.Interpret(mctx, Input{
		Command:     text,
		InvoiceText: invoice,
		Today:       config.BusinessDate(now, loc).Format(time.DateOnly),
		Business:    actor.Business,
	})
	timedOut := mctx.Err() != nil
	cancel()
	switch {
	case err == nil:
	case errors.Is(err, ErrRefused):
		return Result{Kind: KindUnsupported, Message: msgUnsupported}
	case isSpendLimit(err):
		// Over the business's AI allowance (#905): say so; retrying now
		// would not help, unless the allowance could not be checked (#906).
		le, _ := aispend.IsLimit(err)
		return Result{Kind: KindError, Message: le.Message, Retry: le.Retry}
	case timedOut || errors.Is(err, context.DeadlineExceeded):
		return Result{Kind: KindError, Message: msgTimeout, Retry: true}
	default:
		return modelFailure("assistant", fmt.Sprintf(" (workspace %d)", actor.WorkspaceID), err)
	}

	a, err := decodeAnswer(raw)
	if err != nil {
		log.Printf("⚠️ assistant: rejected model answer (workspace %d): %v", actor.WorkspaceID, err)
		return Result{Kind: KindError, Message: msgGarbled, Retry: true}
	}

	if a.Intent == IntentSale || (a.Intent == IntentSupplierInvoice && actor.seesCost()) {
		if ask := rt.foreignWords(ctx, actor, a.Intent, cmd); ask != nil {
			return *ask
		}
	}

	switch a.Intent {
	case IntentClarify:
		q := cleanText(a.Question, 300)
		if q == "" {
			q = msgGarbled
		}
		return Result{Kind: KindClarify, Message: q}
	case IntentUnsupported:
		return Result{Kind: KindUnsupported, Message: msgUnsupported}
	case IntentSale:
		return rt.sale(ctx, actor, a)
	case IntentSupplierInvoice:
		if !actor.seesCost() {
			return Result{Kind: KindDenied, Message: msgDeniedCost}
		}
		if rt.propose {
			return proposeInvoice(a)
		}
		return rt.invoice(ctx, actor, a)
	case IntentGrossProfit:
		return rt.grossProfit(ctx, actor, a.Period, now, loc)
	}
	// decodeAnswer only lets known intents through.
	return Result{Kind: KindError, Message: msgGarbled, Retry: true}
}

// foreignWords is the question to ask when the command or the pasted invoice
// shows an amount in another currency, whatever the model answered.
func (rt *Router) foreignWords(ctx context.Context, actor Actor, intent Intent, cmd Command) *Result {
	shown, err := actor.Business.foreignText(cmd, func() ([]domain.Product, error) {
		return rt.Catalog.ListProducts(ctx, actor.WorkspaceID)
	})
	if err != nil {
		log.Printf("⚠️ assistant: list products (workspace %d): %v", actor.WorkspaceID, err)
		return &Result{Kind: KindError, Message: msgUnavailable, Retry: true}
	}
	if shown == "" {
		return nil
	}
	what := "That sale"
	if intent == IntentSupplierInvoice {
		what = "This invoice"
	}
	return &Result{Kind: KindClarify, Message: actor.Business.foreignQuestion(what, shown)}
}

// grossProfit answers, or proposes, a gross profit question for period.
func (rt *Router) grossProfit(ctx context.Context, actor Actor, period string, now time.Time, loc *time.Location) Result {
	if !actor.seesCost() {
		return Result{Kind: KindDenied, Message: msgDeniedCost}
	}
	res := profitQuery(period, now, loc)
	if res.Kind == KindProfitQuery && rt.Profits != nil {
		if rt.propose {
			return proposeProfit(period)
		}
		return rt.answerProfit(ctx, actor, res.Profit)
	}
	return res
}

func (rt *Router) now() time.Time {
	if rt.Now != nil {
		return rt.Now()
	}
	return time.Now()
}

// answer is the shape the model must return (see Schema). Every field is
// required so the model cannot leave one out; fields that don't apply to
// the intent are empty.
type answer struct {
	Intent   Intent `json:"intent"`
	Question string `json:"question"`
	Sale     struct {
		Lines []struct {
			Product  string `json:"product"`
			Quantity int    `json:"quantity"`
		} `json:"lines"`
		Customer string `json:"customer"`
		Payment  string `json:"payment"`
	} `json:"sale"`
	Invoice struct {
		Supplier string              `json:"supplier"`
		Lines    []answerInvoiceLine `json:"lines"`
	} `json:"invoice"`
	Period string `json:"period"`
	// Currency is the one the command or invoice shows, or "" (see
	// currencyRule).
	Currency string `json:"currency"`
}

// answerInvoiceLine is one invoice line as the model reads it.
type answerInvoiceLine struct {
	Description  string  `json:"description"`
	Quantity     int     `json:"quantity"`
	UnitCost     float64 `json:"unit_cost"`
	UnitsPerCase int     `json:"units_per_case"`
}

// Periods a profit question may cover.
var periods = []string{"today", "yesterday", "this_week", "this_month", "last_month"}

var intents = []Intent{IntentSale, IntentSupplierInvoice, IntentGrossProfit, IntentClarify, IntentUnsupported}

// decodeAnswer decodes exactly one JSON object with only known fields and
// a known intent. Field values are checked per intent later.
func decodeAnswer(raw json.RawMessage) (answer, error) {
	var a answer
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil {
		return answer{}, fmt.Errorf("decode: %w", err)
	}
	if dec.More() {
		return answer{}, errors.New("decode: trailing data")
	}
	if !slices.Contains(intents, a.Intent) {
		return answer{}, fmt.Errorf("unknown intent %q", a.Intent)
	}
	return a, nil
}

// sale checks the proposed lines and matches each to one sellable product
// of the actor's workspace. Anything unclear becomes a question.
func (rt *Router) sale(ctx context.Context, actor Actor, a answer) Result {
	if !actor.recordsSales() {
		return Result{Kind: KindDenied, Message: msgDenied}
	}
	lines := a.Sale.Lines
	if len(lines) == 0 {
		return Result{Kind: KindClarify, Message: "What did they buy, and how many?"}
	}
	if len(lines) > maxSaleLines {
		return Result{Kind: KindError, Message: fmt.Sprintf("A sale can have at most %d lines here.", maxSaleLines)}
	}
	if shown := actor.Business.foreignCurrency(a.Currency); shown != "" {
		return Result{Kind: KindClarify, Message: actor.Business.foreignQuestion("That sale", shown)}
	}
	payment := strings.TrimSpace(a.Sale.Payment)
	if payment != "" && !validPayment(payment) {
		return garbled(actor, "payment %q", payment)
	}
	for _, l := range lines {
		if cleanText(l.Product, maxTextRunes) == "" {
			return garbled(actor, "empty product")
		}
		if l.Quantity < 1 || l.Quantity > maxSaleQuantity {
			return Result{Kind: KindClarify, Message: fmt.Sprintf("How many %s? Enter a whole number from 1 to %d.", cleanText(l.Product, maxTextRunes), maxSaleQuantity)}
		}
	}

	// Only now, with the permission checked and the answer valid, read
	// the catalog, and only the actor's workspace.
	products, err := rt.Catalog.ListProducts(ctx, actor.WorkspaceID)
	if err != nil {
		log.Printf("⚠️ assistant: list products (workspace %d): %v", actor.WorkspaceID, err)
		return Result{Kind: KindError, Message: msgUnavailable, Retry: true}
	}
	draft := &SaleDraft{
		Customer: cleanText(a.Sale.Customer, 100),
		Payment:  payment,
	}
	at := map[int]int{} // product ID -> index in draft.Lines
	for _, l := range lines {
		want := cleanText(l.Product, maxTextRunes)
		matches := matchProducts(products, want)
		switch len(matches) {
		case 0:
			return Result{Kind: KindClarify, Message: fmt.Sprintf("I could not find “%s” in your products. Which product did you mean?", want)}
		case 1:
		default:
			return Result{Kind: KindClarify, Message: fmt.Sprintf("Which “%s”? %s", want, choices(matches))}
		}
		p := matches[0]
		if i, ok := at[p.ID]; ok {
			draft.Lines[i].Quantity += l.Quantity
			if draft.Lines[i].Quantity > maxSaleQuantity {
				return Result{Kind: KindClarify, Message: fmt.Sprintf("How many %s? Enter a whole number from 1 to %d.", p.Name, maxSaleQuantity)}
			}
			continue
		}
		at[p.ID] = len(draft.Lines)
		draft.Lines = append(draft.Lines, SaleLine{ProductID: p.ID, Name: p.Name, Quantity: l.Quantity})
	}
	return Result{Kind: KindSaleDraft, Message: "Check this sale before it is recorded.", Sale: draft}
}

func validPayment(key string) bool {
	for _, m := range domain.PaymentMethods {
		if m.Key == key {
			return true
		}
	}
	return false
}

// matchProducts finds the active products want refers to: an exact name,
// SKU or barcode wins; otherwise every product whose name contains all of
// want's words.
func matchProducts(products []domain.Product, want string) []domain.Product {
	key := normalize(want)
	var exact, partial []domain.Product
	words := strings.Fields(key)
	for _, p := range products {
		if p.Status != domain.ProductStatusActive {
			continue
		}
		name := normalize(p.Name)
		if name == key || (p.SKU != "" && normalize(p.SKU) == key) || slices.ContainsFunc(p.Barcodes, func(b string) bool { return normalize(b) == key }) {
			exact = append(exact, p)
			continue
		}
		if len(words) > 0 && !slices.ContainsFunc(words, func(w string) bool { return !strings.Contains(name, w) }) {
			partial = append(partial, p)
		}
	}
	if len(exact) > 0 {
		return exact
	}
	return partial
}

func normalize(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}

func choices(ps []domain.Product) string {
	names := make([]string, 0, maxChoices)
	for i, p := range ps {
		if i == maxChoices {
			break
		}
		names = append(names, p.Name)
	}
	more := ""
	if len(ps) > maxChoices {
		more = fmt.Sprintf(" (and %d more)", len(ps)-maxChoices)
	}
	return strings.Join(names, ", ") + more + "?"
}

// invoice checks the lines read from a supplier invoice, then matches
// each to the actor's catalog and works out what the new costs do to the
// margins (#572). Only owners and admins get here. A line with no single
// product is reported on the line, never guessed. Nothing is received.
func (rt *Router) invoice(ctx context.Context, actor Actor, a answer) Result {
	if !actor.seesCost() {
		return Result{Kind: KindDenied, Message: msgDeniedCost}
	}
	lines := a.Invoice.Lines
	if len(lines) == 0 {
		return Result{Kind: KindClarify, Message: "Paste or photograph the supplier invoice so I can read its lines."}
	}
	if len(lines) > maxInvoiceLines {
		return Result{Kind: KindError, Message: fmt.Sprintf("An invoice can have at most %d lines here.", maxInvoiceLines)}
	}
	// Never read another currency's costs as this business's (#1342).
	if shown := actor.Business.foreignCurrency(a.Currency); shown != "" {
		return Result{Kind: KindClarify, Message: actor.Business.foreignQuestion("This invoice", shown)}
	}
	money := actor.Business.money()
	draft := &InvoiceDraft{Supplier: cleanText(a.Invoice.Supplier, 100), Currency: money.Code}
	for _, l := range lines {
		desc := cleanText(l.Description, maxTextRunes)
		if desc == "" {
			return Result{Kind: KindError, Message: msgGarbled, Retry: true}
		}
		if l.Quantity < 1 || l.Quantity > maxInvoiceQty {
			return Result{Kind: KindClarify, Message: fmt.Sprintf("How many of “%s” arrived?", desc)}
		}
		if math.IsNaN(l.UnitCost) || math.IsInf(l.UnitCost, 0) || l.UnitCost < 0 || l.UnitCost > maxUnitCost {
			return Result{Kind: KindClarify, Message: fmt.Sprintf("What did one “%s” cost?", desc)}
		}
		if l.UnitsPerCase < 0 || l.UnitsPerCase > maxCaseUnits {
			return Result{Kind: KindClarify, Message: fmt.Sprintf("How many single units are in one case of “%s”?", desc)}
		}
		per := l.UnitsPerCase
		if per == 1 {
			per = 0 // a "case" of one is a single unit
		}
		draft.Lines = append(draft.Lines, InvoiceLine{
			Description: desc, Quantity: l.Quantity, UnitCost: math.Round(l.UnitCost*100) / 100, UnitsPerCase: per,
		})
	}

	// Only now, with the permission checked and the answer valid, read
	// the catalog, and only the actor's workspace.
	products, err := rt.Catalog.ListProducts(ctx, actor.WorkspaceID)
	if err != nil {
		log.Printf("⚠️ assistant: list products (workspace %d): %v", actor.WorkspaceID, err)
		return Result{Kind: KindError, Message: msgUnavailable, Retry: true}
	}
	matchInvoiceLines(draft, products, money)
	msg := "Check these invoice lines before anything is received."
	switch {
	case draft.Unresolved == 1:
		msg += " 1 line needs its product chosen."
	case draft.Unresolved > 1:
		msg += fmt.Sprintf(" %d lines need their product chosen.", draft.Unresolved)
	}
	switch {
	case draft.MarginDrops == 1:
		msg += " 1 margin drops at the new cost."
	case draft.MarginDrops > 1:
		msg += fmt.Sprintf(" %d margins drop at the new costs.", draft.MarginDrops)
	}
	return Result{Kind: KindInvoiceDraft, Message: msg, Invoice: draft}
}

// profitQuery turns a period into a shop-local [From, To) range.
func profitQuery(period string, now time.Time, loc *time.Location) Result {
	if !slices.Contains(periods, period) {
		return Result{Kind: KindClarify, Message: "For which day or month? For example today, yesterday, this week or this month."}
	}
	today := config.BusinessDate(now, loc)
	var from, to time.Time // civil dates (UTC midnight carriers)
	switch period {
	case "today":
		from, to = today, today.AddDate(0, 0, 1)
	case "yesterday":
		from, to = today.AddDate(0, 0, -1), today
	case "this_week": // weeks start on Monday
		back := (int(today.Weekday()) + 6) % 7
		from, to = today.AddDate(0, 0, -back), today.AddDate(0, 0, 1)
	case "this_month":
		from, to = time.Date(today.Year(), today.Month(), 1, 0, 0, 0, 0, time.UTC), today.AddDate(0, 0, 1)
	case "last_month":
		to = time.Date(today.Year(), today.Month(), 1, 0, 0, 0, 0, time.UTC)
		from = to.AddDate(0, -1, 0)
	}
	label := strings.ReplaceAll(period, "_", " ")
	return Result{Kind: KindProfitQuery, Message: "Gross profit, " + label + ".", Profit: &ProfitQuery{
		Period:   period,
		Label:    label,
		From:     config.BusinessDayStart(from, loc),
		To:       config.BusinessDayStart(to, loc),
		FirstDay: from.Format(time.DateOnly),
		LastDay:  to.AddDate(0, 0, -1).Format(time.DateOnly),
	}}
}

// grossProfitNote keeps gross profit from being read as take-home money.
const grossProfitNote = "Gross profit is net sales minus the cost of the goods sold. It is not net income: rent, wages and other expenses are not taken off."

// answerProfit fills q from the dashboard's profit calculation. It states
// only what the records show: with a missing cost there is no figure, and
// with no sales there is no margin.
func (rt *Router) answerProfit(ctx context.Context, actor Actor, q *ProfitQuery) Result {
	first, _ := time.Parse(time.DateOnly, q.FirstDay)
	last, _ := time.Parse(time.DateOnly, q.LastDay)
	snap, err := rt.Profits.Profit(ctx, actor.WorkspaceID, first, last)
	if err != nil {
		log.Printf("⚠️ assistant: profit (workspace %d): %v", actor.WorkspaceID, err)
		return Result{Kind: KindError, Message: msgUnavailable, Retry: true}
	}
	c := actor.Business.money()
	q.Answered, q.Currency = true, c.Code
	q.NetSales, q.Cost = snap.RevenueCents, snap.KnownCostCents
	q.Sales, q.MissingCosts, q.MissingReturn = snap.TotalOrders, snap.MissingOrders, snap.MissingReversals
	q.Note = grossProfitNote
	span := url.Values{"from": {q.FirstDay}, "to": {q.LastDay}}.Encode()
	q.Sources = []Link{
		{Label: "Sales and costs report", Href: "/executive?" + span},
		{Label: "Sales records (CSV)", Href: "/executive/export.csv?kind=sales&" + span},
		{Label: "Ledger", Href: "/ledger?" + span},
	}

	var msg string
	gp, ok := snap.GrossProfit()
	switch {
	case !ok:
		n := snap.MissingOrders + snap.MissingReversals
		msg = fmt.Sprintf("I can't give a gross profit for %s: %d %s no cost recorded. The sales and costs report lists what needs a cost. Sales already made may keep the cost they had.",
			q.Label, n, plural(n, "sale or return has", "sales or returns have"))
	case snap.TotalOrders == 0 && snap.RevenueCents == 0:
		zero := int64(0)
		q.GrossProfit = &zero
		msg = fmt.Sprintf("No completed sales %s, so there is no gross profit yet.", q.Label)
	default:
		q.GrossProfit = &gp
		msg = fmt.Sprintf("Gross profit %s: %s on %s of net sales", q.Label, c.Cents(gp), c.Cents(snap.RevenueCents))
		if snap.RevenueCents > 0 {
			m := math.Round(float64(gp)/float64(snap.RevenueCents)*1000) / 10
			q.Margin = &m
			msg += fmt.Sprintf(" (%.1f%% margin)", m)
		}
		msg += "."
		if snap.EstimatedCostCents != 0 {
			msg += fmt.Sprintf(" The margin is incomplete for dishes: %s of the cost is your own estimate, not what they cost to make.", c.Cents(snap.EstimatedCostCents))
		}
		if snap.UncountedCostCents != 0 {
			msg += fmt.Sprintf(" It includes %s for ingredients your sales used beyond your stock count.", c.Cents(snap.UncountedCostCents))
		}
	}
	return Result{Kind: KindProfitAnswer, Message: msg, Profit: q}
}

func plural(n int64, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// cleanText collapses whitespace, drops control characters and cuts s to
// max runes.
func cleanText(s string, max int) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > max {
		s = string([]rune(s)[:max])
	}
	return s
}

func garbled(actor Actor, format string, args ...any) Result {
	log.Printf("⚠️ assistant: rejected model answer (workspace %d): "+format, append([]any{actor.WorkspaceID}, args...)...)
	return Result{Kind: KindError, Message: msgGarbled, Retry: true}
}

// isSpendLimit reports whether a model call was refused by the AI spending
// guard (#905).
func isSpendLimit(err error) bool {
	_, ok := aispend.IsLimit(err)
	return ok
}
