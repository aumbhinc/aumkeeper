// Package assistant turns an owner's typed or spoken command into a
// validated draft or a read-only query (#565).
//
// The contract:
//
//   - The business and role come from the session (Actor), never from the
//     model or the command text.
//   - Permissions are checked before any record is read or any draft is
//     built.
//   - The model's answer is untrusted: it is decoded strictly and checked
//     against the allowed intents and fields. Anything else becomes a
//     clarification or a recoverable error.
//   - Nothing here writes. The Router depends only on read-only interfaces,
//     so no model answer can commit a sale, a restock or anything else;
//     committing an approved draft is #567.
package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// Actor is who is asking, as the session says. Handlers build it from the
// signed-in account; it is never filled from request bodies.
type Actor struct {
	WorkspaceID int
	UserID      int
	Role        string
	// Business is the workspace's country and currency (#1342). The
	// executor reads it again from the database before a tool runs.
	Business Business
}

// seesCost reports whether the actor may see costs and margins: owners and
// admins, as on product pages (canPrice) and in reports.
func (a Actor) seesCost() bool {
	return a.Role == domain.RoleOwner || a.Role == domain.RoleAdmin
}

// recordsSales reports whether the actor may start a sale: every member of
// the workspace, as on the add order page.
func (a Actor) recordsSales() bool {
	return a.seesCost() || a.Role == domain.RoleMember
}

// Intent is what the model decided the owner asked for.
type Intent string

const (
	IntentSale            Intent = "record_sale"
	IntentSupplierInvoice Intent = "supplier_invoice"
	IntentGrossProfit     Intent = "gross_profit"
	IntentClarify         Intent = "clarify"
	IntentUnsupported     Intent = "unsupported"
)

// Kind is the kind of Result the caller gets back.
type Kind string

const (
	KindSaleDraft    Kind = "sale_draft"
	KindInvoiceDraft Kind = "invoice_draft"
	KindProfitQuery  Kind = "profit_query"
	KindProfitAnswer Kind = "profit_answer"
	KindClarify      Kind = "clarify"
	KindUnsupported  Kind = "unsupported"
	KindDenied       Kind = "denied"
	KindError        Kind = "error"
)

// Command is one request from the command bar. InvoiceText is text read
// from a supplier invoice (typed, pasted or from a photo); it is data only.
type Command struct {
	Text        string `json:"text"`
	InvoiceText string `json:"invoice_text,omitempty"`
}

// Limits on what a command may carry.
const (
	MaxCommandRunes = 500
	MaxInvoiceRunes = 20000
)

// Result is the router's answer. Exactly one of Sale, Invoice and Profit is
// set for the draft and query kinds; the others carry only Message. Retry
// says the same command may work if sent again (timeouts, provider errors,
// a garbled answer).
type Result struct {
	Kind    Kind   `json:"kind"`
	Message string `json:"message"`
	Retry   bool   `json:"retry,omitempty"`
	// RetryAfter is how many seconds to wait before sending again when
	// the provider is busy (#959); the page keeps Send off until then.
	RetryAfter int           `json:"retry_after,omitempty"`
	Sale       *SaleDraft    `json:"sale,omitempty"`
	Invoice    *InvoiceDraft `json:"invoice,omitempty"`
	Profit     *ProfitQuery  `json:"profit,omitempty"`
	// Links are pages to read next (public answers).
	Links []Link `json:"links,omitempty"`
	// Call, set only by RouteProposal, is a checked request to run a tool
	// through the executor. It never leaves the server.
	Call *ToolCall `json:"-"`
}

// SaleDraft is a proposed counter sale. It carries no prices: the order
// service prices it when the owner reviews it (#569), so a preview can
// never disagree with what would be charged.
type SaleDraft struct {
	Lines    []SaleLine `json:"lines"`
	Customer string     `json:"customer,omitempty"`
	Payment  string     `json:"payment,omitempty"`
}

// SaleLine is one product of the workspace's catalog and how many.
type SaleLine struct {
	ProductID int    `json:"product_id"`
	Name      string `json:"name"`
	Quantity  int    `json:"quantity"`
}

// InvoiceDraft is a supplier invoice read into lines, each matched to the
// workspace's catalog (#572). Unresolved counts the lines with no single
// product; MarginDrops the matched lines whose margin falls at the
// invoice's cost. Nothing is received from a draft.
type InvoiceDraft struct {
	Supplier    string        `json:"supplier,omitempty"`
	Currency    string        `json:"currency"` // of every amount here
	Lines       []InvoiceLine `json:"lines"`
	Unresolved  int           `json:"unresolved"`
	MarginDrops int           `json:"margin_drops"`
}

// InvoiceLine is one line as printed on the supplier's invoice: Quantity
// of the counted item at UnitCost each. UnitsPerCase is how many single
// units one counted item holds when the invoice counts cases, and 0 when
// it counts single units. Status says how the line was matched (see
// InvoiceMatched); Check is what the owner should look at, if anything.
type InvoiceLine struct {
	Description  string          `json:"description"`
	Quantity     int             `json:"quantity"`
	UnitCost     float64         `json:"unit_cost"`
	UnitsPerCase int             `json:"units_per_case,omitempty"`
	Status       string          `json:"status,omitempty"`
	Match        *InvoiceMatch   `json:"match,omitempty"`
	Choices      []InvoiceChoice `json:"choices,omitempty"`
	Check        string          `json:"check,omitempty"`
}

// ProfitQuery is a read-only question about gross profit over a shop-local
// period: the instants [From, To) and the same days, FirstDay to LastDay
// inclusive (YYYY-MM-DD). Label names the period for people ("today").
type ProfitQuery struct {
	Period   string    `json:"period"`
	Label    string    `json:"label"`
	From     time.Time `json:"from"`
	To       time.Time `json:"to"`
	FirstDay string    `json:"first_day"`
	LastDay  string    `json:"last_day"`

	// The answer (#568), set when the router has a ProfitReader. Figures
	// are in hundredths of Currency. GrossProfit and Margin are nil when
	// they cannot be stated: costs are missing, or (for Margin) there are
	// no sales.
	Answered      bool     `json:"answered"`
	Currency      string   `json:"currency,omitempty"`
	NetSales      int64    `json:"net_sales"`
	Cost          int64    `json:"cost"`
	GrossProfit   *int64   `json:"gross_profit,omitempty"`
	Margin        *float64 `json:"margin,omitempty"` // percent
	Sales         int64    `json:"sales"`
	MissingCosts  int64    `json:"missing_costs"`   // sales with a line lacking a cost
	MissingReturn int64    `json:"missing_returns"` // returns lacking a cost
	Note          string   `json:"note,omitempty"`
	Sources       []Link   `json:"sources,omitempty"`
}

// Link is a page where the owner can check the records behind an answer.
type Link struct {
	Label string `json:"label"`
	Href  string `json:"href"`
}

// Interpreter asks a model what a command means. It returns the model's raw
// JSON answer, which the Router validates. Input.Today is the shop-local
// date, so "today" means the shop's day.
type Interpreter interface {
	Interpret(ctx context.Context, in Input) (json.RawMessage, error)
}

// Input is what the Interpreter sees.
type Input struct {
	Command     string
	InvoiceText string
	Today       string // YYYY-MM-DD, shop-local
	Business    Business
}

// ErrRefused is returned by an Interpreter when the model declined.
var ErrRefused = errors.New("assistant: model declined the request")

// ProfitReader reads one workspace's gross profit inputs for the days
// from..to inclusive (civil dates). It is the dashboard's own calculation
// (repository.ProfitSnapshot), so both always agree.
type ProfitReader interface {
	Profit(ctx context.Context, workspaceID int, from, to time.Time) (repository.ProfitSnapshot, error)
}

// Catalog reads a workspace's products. It is read-only on purpose.
type Catalog interface {
	ListProducts(ctx context.Context, workspaceID int) ([]domain.Product, error)
}
