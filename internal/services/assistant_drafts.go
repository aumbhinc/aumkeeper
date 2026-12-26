package services

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"aumkeeper/internal/assistant"
	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// SaleDrafts reviews, edits, cancels and confirms the command assistant's
// sale drafts (#569, #567). Confirming places the sale through
// OrderService.CreateSale, the same path as the order page, with the
// draft's one-time key, so a sale is placed once however often it is
// confirmed.
type SaleDrafts struct {
	Drafts   DraftStore
	Orders   *OrderService
	Products interface {
		ListProducts(ctx context.Context, workspaceID int) ([]domain.Product, error)
	}
}

// DraftStore is where drafts live (repository.AssistantDrafts).
type DraftStore interface {
	Create(ctx context.Context, ws, by int, kind string, payload json.RawMessage) (repository.AssistantDraft, error)
	Get(ctx context.Context, ws, id int) (repository.AssistantDraft, error)
	Update(ctx context.Context, ws, id, version int, payload json.RawMessage) (repository.AssistantDraft, error)
	Cancel(ctx context.Context, ws, id, version int) (repository.AssistantDraft, error)
	Claim(ctx context.Context, ws, id, version int) (repository.AssistantDraft, error)
	Release(ctx context.Context, ws, id, version int) (bool, error)
	MarkPosted(ctx context.Context, ws, id, version, orderID, by int, approval json.RawMessage) (repository.AssistantDraft, error)
	MemberRole(ctx context.Context, ws, userID int) (string, error)
}

// SalePreview is what the owner reviews: every line with its server price
// and stock change, the totals, and what is missing before it can be
// confirmed.
type SalePreview struct {
	ID       int           `json:"id"`
	Version  int           `json:"version"`
	Status   string        `json:"status"`
	Lines    []PreviewLine `json:"lines"`
	Customer string        `json:"customer,omitempty"`
	Payment  string        `json:"payment"`
	Currency string        `json:"currency"` // of every amount here
	Subtotal int64         `json:"subtotal"` // cents
	Tax      int64         `json:"tax"`
	Total    int64         `json:"total"`
	// TaxIncluded means Tax is inside Subtotal and Total, not added (#1339).
	TaxIncluded bool `json:"tax_included,omitempty"`
	// Missing lists what must be fixed before confirming.
	Missing    []string `json:"missing,omitempty"`
	CanConfirm bool     `json:"can_confirm"`
	OrderID    int      `json:"order_id,omitempty"`
	OrderHref  string   `json:"order_href,omitempty"`
	Payments   []string `json:"payments"` // allowed payment keys
	// Quote fingerprints exactly what the owner sees and the draft it
	// belongs to: workspace, draft, version and a hash of the draft's
	// content (#913), then payment, every line's product, quantity and
	// unit price, and the totals. Confirming must send it back, so a price
	// that changed after the preview is caught instead of charged, and an
	// approval given for one draft cannot commit another.
	Quote string `json:"quote"`
}

// PreviewLine is one product line.
type PreviewLine struct {
	ProductID   int    `json:"product_id"`
	Name        string `json:"name"`
	Quantity    int    `json:"quantity"`
	Unit        int64  `json:"unit"` // cents
	Net         int64  `json:"net"`
	PriceNote   string `json:"price_note,omitempty"`
	StockBefore int    `json:"stock_before"`
	StockAfter  int    `json:"stock_after"`
	// tax is the LineTax.Code of the product's tax category, "" for none:
	// part of what an approval covers.
	tax string
}

// DraftError is a problem the owner can act on; Message says what to do.
// Stale means the draft or prices changed and the preview was refreshed.
type DraftError struct {
	Message string
	Stale   bool
}

func (e *DraftError) Error() string { return e.Message }

var (
	errDraftGone    = &DraftError{Message: "That draft is not available any more. Ask again to start a new one."}
	errDraftChanged = &DraftError{Message: "This draft changed since you looked. Check it again, then confirm.", Stale: true}
)

// Save stores a sale draft and returns its preview. The draft is checked
// with Clean first, whoever made it (#912): the preview, and the sale an
// approval commits, are built from the same validated lines, never from
// input that skipped the check.
func (s *SaleDrafts) Save(ctx context.Context, ws int, by domain.User, d assistant.SaleDraft) (SalePreview, error) {
	d, err := s.Clean(ctx, ws, d)
	if err != nil {
		return SalePreview{}, err
	}
	payload, err := json.Marshal(d)
	if err != nil {
		return SalePreview{}, err
	}
	row, err := s.Drafts.Create(ctx, ws, by.ID, "sale", payload)
	if err != nil {
		return SalePreview{}, err
	}
	return s.preview(ctx, row)
}

// Preview returns a draft's current preview, priced now.
func (s *SaleDrafts) Preview(ctx context.Context, ws, id int) (SalePreview, error) {
	row, err := s.get(ctx, ws, id)
	if err != nil {
		return SalePreview{}, err
	}
	return s.preview(ctx, row)
}

// PreviewOwn returns the preview of a draft that author made. Anyone
// else's draft answers as one that does not exist, so a person allowed to
// see only their own work (a specialist under an owner's grant, #643)
// cannot read the team's drafts, their customers or their totals.
func (s *SaleDrafts) PreviewOwn(ctx context.Context, ws, id, author int) (SalePreview, error) {
	row, err := s.get(ctx, ws, id)
	if err != nil {
		return SalePreview{}, err
	}
	if author <= 0 || row.CreatedBy != author {
		return SalePreview{}, errDraftGone
	}
	return s.preview(ctx, row)
}

// Clean checks a sale against workspace ws's catalog: every product must
// be one of its active products, quantities in range, the payment a known
// method. Repeated products are merged and zero quantities dropped. Edit
// and Aum's record_sale tool (#641) both use it, so a draft is checked the
// same way however it was made.
func (s *SaleDrafts) Clean(ctx context.Context, ws int, d assistant.SaleDraft) (assistant.SaleDraft, error) {
	products, err := s.Products.ListProducts(ctx, ws)
	if err != nil {
		return assistant.SaleDraft{}, err
	}
	byID := map[int]domain.Product{}
	for _, p := range products {
		byID[p.ID] = p
	}
	clean := assistant.SaleDraft{Customer: strings.TrimSpace(d.Customer), Payment: d.Payment}
	if len([]rune(clean.Customer)) > 100 {
		return assistant.SaleDraft{}, &DraftError{Message: "Keep the customer name under 100 characters."}
	}
	if clean.Payment != "" && !validPaymentKey(clean.Payment) {
		return assistant.SaleDraft{}, &DraftError{Message: "Choose how they paid."}
	}
	seen := map[int]int{}
	for _, l := range d.Lines {
		if l.Quantity == 0 {
			continue // removed
		}
		p, ok := byID[l.ProductID]
		if !ok || p.Status != domain.ProductStatusActive {
			return assistant.SaleDraft{}, &DraftError{Message: "One of those products is not for sale any more. Remove it and try again."}
		}
		if l.Quantity < 1 || l.Quantity > MaxOrderQuantity {
			return assistant.SaleDraft{}, &DraftError{Message: fmt.Sprintf("Quantities must be between 1 and %d.", MaxOrderQuantity)}
		}
		if i, ok := seen[p.ID]; ok {
			clean.Lines[i].Quantity += l.Quantity
			continue
		}
		seen[p.ID] = len(clean.Lines)
		clean.Lines = append(clean.Lines, assistant.SaleLine{ProductID: p.ID, Name: p.Name, Quantity: l.Quantity})
	}
	return clean, nil
}

// Edit replaces the lines, customer and payment of a pending draft at
// version. Every product must be one of the workspace's active products.
// The returned preview has the next version; the old one can no longer be
// confirmed. Only the draft's author, or the business's owner or an admin,
// may edit it; anyone else gets the answer for a draft that does not exist.
func (s *SaleDrafts) Edit(ctx context.Context, ws, id, version int, by domain.User, d assistant.SaleDraft) (SalePreview, error) {
	if _, err := s.mayChange(ctx, ws, id, by); err != nil {
		return SalePreview{}, err
	}
	clean, err := s.Clean(ctx, ws, d)
	if err != nil {
		return SalePreview{}, err
	}
	payload, err := json.Marshal(clean)
	if err != nil {
		return SalePreview{}, err
	}
	row, err := s.Drafts.Update(ctx, ws, id, version, payload)
	if errors.Is(err, repository.ErrDraftChanged) {
		return SalePreview{}, errDraftChanged
	}
	if err != nil {
		return SalePreview{}, err
	}
	return s.preview(ctx, row)
}

// Cancel cancels a pending draft at version, or one an interrupted
// confirmation left locked when no sale was placed (any member may clear
// it, for example after its author lost access). Business records are not
// touched; cancelling twice is fine. Only the draft's author, or the
// business's owner or an admin, may cancel it; anyone else gets the answer
// for a draft that does not exist.
func (s *SaleDrafts) Cancel(ctx context.Context, ws, id, version int, by domain.User) (SalePreview, error) {
	cur, err := s.mayChange(ctx, ws, id, by)
	if err != nil {
		return SalePreview{}, err
	}
	if cur.Status == repository.DraftPosting {
		// A sale placed before SaleGuard existed has no posted draft yet.
		placed, err := s.Orders.PlacedWith(ctx, ws, cur.ClientToken)
		if err != nil {
			return SalePreview{}, err
		}
		if placed != 0 {
			return SalePreview{}, &DraftError{Message: "This sale was already recorded. Confirm it to see the sale.", Stale: true}
		}
	}
	row, err := s.Drafts.Cancel(ctx, ws, id, version)
	if errors.Is(err, repository.ErrDraftChanged) {
		return SalePreview{}, errDraftChanged
	}
	if errors.Is(err, repository.ErrNotFound) {
		return SalePreview{}, errDraftGone
	}
	if err != nil {
		return SalePreview{}, err
	}
	return s.preview(ctx, row)
}

// Approval is one confirmation: the exact draft version and quote the
// owner saw, and who confirmed it (the signed-in user). The quote binds
// it to the draft's workspace, ID and content hash as well (#913).
type Approval struct {
	Version int
	Quote   string
	By      domain.User
}

// approvalRecord is what is stored with a posted draft for audit: who
// approved it, in which workspace, which draft at which version and with
// which content hash, the quote they approved if this confirmation
// verified it, and the lines and totals of the order that was actually
// placed (read back from the order, never from the catalog after the
// fact).
type approvalRecord struct {
	ApprovedBy  int            `json:"approved_by"`
	WorkspaceID int            `json:"workspace_id"`
	DraftID     int            `json:"draft_id"`
	DraftHash   string         `json:"draft_hash"`
	Version     int            `json:"version"`
	Quote       string         `json:"quote,omitempty"`
	Payments    []string       `json:"payments"`
	Lines       []approvedLine `json:"lines"`
	Subtotal    int64          `json:"subtotal"` // cents
	Tax         int64          `json:"tax"`
	TaxIncluded bool           `json:"tax_included,omitempty"` // inside Total, not added
	Total       int64          `json:"total"`
	OrderID     int            `json:"order_id"`
}

type approvedLine struct {
	ProductID int    `json:"product_id"`
	Name      string `json:"name"`
	Quantity  int    `json:"quantity"`
	Unit      int64  `json:"unit"` // cents
	Net       int64  `json:"net"`
	Tax       string `json:"tax,omitempty"` // LineTax.Code of a tax category
}

var (
	errNotYourDraft = &DraftError{Message: "Only the person who asked for this sale can confirm it."}
	errNoPermission = &DraftError{Message: "Your account cannot record sales here."}
)

// saleRoles may confirm a sale draft.
var saleRoles = []string{domain.RoleOwner, domain.RoleAdmin, domain.RoleMember}

// Confirm places the sale for the exact draft version and quote the owner
// approved. The approval is bound to the draft's own workspace, to its
// content (the quote carries a hash of it, and the sale's transaction
// checks the locked draft against that hash) and to the person who made
// the draft; their role is checked up front and again inside the sale's
// transaction. Prices, quantities and stock are rechecked at commit. A
// draft already posted returns its order: retries and double taps get one
// sale. Stale prices, short stock or an edit meanwhile return a
// *DraftError and leave the draft pending, so it can be checked and
// confirmed again. The sale itself is one transaction
// (OrderService.CreateSale): a failure part way leaves nothing behind.
func (s *SaleDrafts) Confirm(ctx context.Context, ws, id int, a Approval) (SalePreview, error) {
	row, err := s.get(ctx, ws, id)
	if err != nil {
		return SalePreview{}, err
	}
	// A draft whose author is gone has nobody who can approve it.
	if row.CreatedBy == 0 || row.CreatedBy != a.By.ID {
		return SalePreview{}, errNotYourDraft
	}
	// Fail fast on a revoked role; CreateSale checks again in its
	// transaction.
	switch role, err := s.Drafts.MemberRole(ctx, ws, a.By.ID); {
	case errors.Is(err, repository.ErrNotFound):
		return SalePreview{}, errNoPermission
	case err != nil:
		return SalePreview{}, err
	case !slices.Contains(saleRoles, role):
		return SalePreview{}, errNoPermission
	}
	switch {
	case row.Status == repository.DraftPosted:
		return s.preview(ctx, row) // already done: same result
	case row.Status == repository.DraftCancelled:
		return SalePreview{}, &DraftError{Message: "This draft was cancelled. Ask again to start a new one."}
	case row.Version != a.Version:
		return SalePreview{}, errDraftChanged
	}
	if row.Status == repository.DraftPosting {
		// An earlier confirmation may have placed the sale and lost its
		// connection before recording it: finish that one, whatever the
		// stock or prices say now. Its quote was verified then, not now,
		// so none is recorded.
		placed, err := s.Orders.PlacedWith(ctx, ws, row.ClientToken)
		if err != nil {
			return SalePreview{}, err
		}
		if placed != 0 {
			return s.markPosted(ctx, row, placed, a.By, "")
		}
	}
	pv, err := s.preview(ctx, row)
	if err != nil {
		return SalePreview{}, err
	}
	var refuse *DraftError
	switch {
	case len(pv.Missing) > 0:
		refuse = &DraftError{Message: strings.Join(pv.Missing, " ")}
	case a.Quote != pv.Quote:
		refuse = &DraftError{Stale: true, Message: fmt.Sprintf(
			"Prices changed since you checked. The total is now %s. Check the sale again, then confirm.", currency.For(pv.Currency).Plain(pv.Total))}
	}
	if refuse != nil {
		if row.Status == repository.DraftPosting {
			// Nothing was placed (checked above): unlock the draft an
			// interrupted confirmation left behind, so it can be fixed,
			// confirmed at today's prices or cancelled.
			// A sale in flight holds the draft row, so this waits for it
			// and then releases nothing.
			released, err := s.Drafts.Release(ctx, ws, id, a.Version)
			if err != nil {
				return SalePreview{}, err
			}
			if !released {
				return s.settled(ctx, ws, id)
			}
		}
		return SalePreview{}, refuse
	}
	// The approval covers exactly the content that was priced in pv; the
	// sale's transaction checks the locked draft still hashes to it.
	approved := repository.DraftHash(row.Payload)
	// Lock the draft against edits while the sale is placed.
	row, err = s.Drafts.Claim(ctx, ws, id, a.Version)
	if errors.Is(err, repository.ErrDraftChanged) {
		return s.settled(ctx, ws, id)
	}
	if err != nil {
		return SalePreview{}, err
	}
	var d assistant.SaleDraft
	if err := json.Unmarshal(row.Payload, &d); err != nil {
		return SalePreview{}, err
	}
	order := domain.Order{WorkspaceID: ws, WalkIn: true, ClientToken: row.ClientToken, Notes: "Recorded with the assistant"}
	for _, l := range d.Lines {
		order.Items = append(order.Items, domain.OrderItem{ProductID: l.ProductID, Quantity: l.Quantity})
	}
	in := SaleInput{Payments: []PaymentInput{{Amount: domain.Dollars(pv.Total), Method: d.Payment}}}
	guard := repository.SaleGuard{DraftID: id, Version: a.Version, PayloadHash: approved, ApproverID: a.By.ID, Roles: saleRoles,
		Posted: func(o domain.Order) (json.RawMessage, error) {
			// The order must be exactly what was approved, or nothing.
			rec := recordFor(o, row, a.By, "")
			if q := orderQuote(rec, d.Payment); q != pv.Quote {
				return nil, errQuoteMismatch
			}
			rec.Quote = pv.Quote
			return json.Marshal(rec)
		}}
	_, err = s.Orders.CreateSale(repository.WithSaleGuard(ctx, guard), order, in, a.By)
	var placed *AlreadyPlacedError
	var field *FieldError
	switch {
	case err == nil:
		// The draft was posted in the sale's own transaction.
		return s.settled(ctx, ws, id)
	case errors.As(err, &placed):
		// Placed earlier without a guard (before this release): record it.
		return s.markPosted(ctx, row, placed.OrderID, a.By, "")
	case errors.Is(err, repository.ErrDraftChanged):
		// Edited, cancelled, released or posted by someone else first.
		return s.settled(ctx, ws, id)
	case errors.As(err, &field), errors.Is(err, repository.ErrApproverNotAllowed), errors.Is(err, errQuoteMismatch),
		errors.Is(err, repository.ErrDraftAltered):
		// Nothing was placed: prices, stock, products, the draft's content
		// or the approver's role changed.
		released, rerr := s.Drafts.Release(ctx, ws, id, a.Version)
		if rerr != nil {
			return SalePreview{}, rerr
		}
		if !released {
			return s.settled(ctx, ws, id)
		}
		switch {
		case field != nil:
			return SalePreview{}, &DraftError{Message: field.Msg, Stale: true}
		case errors.Is(err, errQuoteMismatch):
			return SalePreview{}, errPricesMoved
		case errors.Is(err, repository.ErrDraftAltered):
			return SalePreview{}, errDraftChanged
		}
		return SalePreview{}, errNoPermission
	default:
		// Unknown outcome (for example a timeout): the draft stays locked
		// and confirming again resumes safely with the same one-time key;
		// if nothing was placed it can also be cancelled.
		return SalePreview{}, err
	}
}

var (
	errQuoteMismatch = errors.New("placed order does not match the approved quote")
	errPricesMoved   = &DraftError{Stale: true, Message: "Prices changed while the sale was being recorded. Nothing was recorded. Check the sale again, then confirm."}
)

// recordFor builds the audit record from the order actually placed for
// draft row.
func recordFor(o domain.Order, row repository.AssistantDraft, by domain.User, quote string) approvalRecord {
	rec := approvalRecord{ApprovedBy: by.ID, WorkspaceID: row.WorkspaceID, DraftID: row.ID, DraftHash: repository.DraftHash(row.Payload),
		Version: row.Version, Quote: quote, Payments: []string{}, Lines: []approvedLine{},
		Subtotal: domain.Cents(o.Subtotal), Tax: domain.Cents(o.Tax), TaxIncluded: o.TaxInclusive, Total: domain.Cents(o.Total), OrderID: o.ID}
	for _, it := range o.Items {
		l := approvedLine{ProductID: it.ProductID, Name: it.Name, Quantity: it.Quantity,
			Unit: domain.Cents(it.UnitPrice), Net: domain.Cents(it.LineTotal)}
		if it.Sold.Category != "" {
			l.Tax = it.Sold.Code()
		}
		rec.Lines = append(rec.Lines, l)
	}
	for _, p := range o.Payments {
		rec.Payments = append(rec.Payments, p.Method)
	}
	return rec
}

// orderQuote is the quote of a placed order, to compare with the quote
// the owner approved.
func orderQuote(rec approvalRecord, payment string) string {
	lines := make([]PreviewLine, len(rec.Lines))
	for i, l := range rec.Lines {
		lines[i] = PreviewLine{ProductID: l.ProductID, Quantity: l.Quantity, Unit: l.Unit, tax: l.Tax}
	}
	return quote(draftRef{rec.WorkspaceID, rec.DraftID, rec.Version, rec.DraftHash},
		SalePreview{Payment: payment, Lines: lines, Subtotal: rec.Subtotal, Tax: rec.Tax, Total: rec.Total})
}

// markPosted records the order a confirmation placed, with what was
// approved, and returns the posted preview. quote is the quote this
// confirmation verified against the server's prices, or "" if it did not.
func (s *SaleDrafts) markPosted(ctx context.Context, row repository.AssistantDraft, orderID int, by domain.User, quote string) (SalePreview, error) {
	o, err := s.Orders.GetOrder(ctx, row.WorkspaceID, orderID)
	if err != nil {
		return SalePreview{}, err
	}
	rec := recordFor(o, row, by, quote)
	raw, err := json.Marshal(rec)
	if err != nil {
		return SalePreview{}, err
	}
	posted, err := s.Drafts.MarkPosted(ctx, row.WorkspaceID, row.ID, row.Version, orderID, by.ID, raw)
	if errors.Is(err, repository.ErrDraftChanged) {
		return s.settled(ctx, row.WorkspaceID, row.ID)
	}
	if err != nil {
		return SalePreview{}, err
	}
	return s.preview(ctx, posted)
}

// settled answers a confirmation that lost a race: the draft is posted
// (same result), or it changed and must be reviewed again.
func (s *SaleDrafts) settled(ctx context.Context, ws, id int) (SalePreview, error) {
	row, err := s.get(ctx, ws, id)
	if err != nil {
		return SalePreview{}, err
	}
	if row.Status == repository.DraftPosted {
		return s.preview(ctx, row)
	}
	return SalePreview{}, errDraftChanged
}

// mayChange loads draft id and checks that by may edit or cancel it: its
// author, or the owner or an admin of the workspace (role read now, not
// from the session). Everyone else, including a person removed from the
// business, gets errDraftGone, the same as for a draft that is not there.
func (s *SaleDrafts) mayChange(ctx context.Context, ws, id int, by domain.User) (repository.AssistantDraft, error) {
	row, err := s.get(ctx, ws, id)
	if err != nil {
		return row, err
	}
	role, err := s.Drafts.MemberRole(ctx, ws, by.ID)
	if errors.Is(err, repository.ErrNotFound) {
		return repository.AssistantDraft{}, errDraftGone
	}
	if err != nil {
		return repository.AssistantDraft{}, err
	}
	isAuthor := row.CreatedBy != 0 && row.CreatedBy == by.ID
	if !isAuthor && role != domain.RoleOwner && role != domain.RoleAdmin {
		return repository.AssistantDraft{}, errDraftGone
	}
	return row, nil
}

func (s *SaleDrafts) get(ctx context.Context, ws, id int) (repository.AssistantDraft, error) {
	row, err := s.Drafts.Get(ctx, ws, id)
	if errors.Is(err, repository.ErrNotFound) {
		return row, errDraftGone
	}
	if err == nil && row.Kind != "sale" {
		return row, errDraftGone
	}
	return row, err
}

// preview prices the draft with the catalog's current prices, the way the
// sale will be priced (walk-in, retail level, the workspace's tax rate).
func (s *SaleDrafts) preview(ctx context.Context, row repository.AssistantDraft) (SalePreview, error) {
	var d assistant.SaleDraft
	if err := json.Unmarshal(row.Payload, &d); err != nil {
		return SalePreview{}, err
	}
	pv := SalePreview{ID: row.ID, Version: row.Version, Status: row.Status, Customer: d.Customer, Payment: d.Payment,
		Currency: currency.For(row.Currency).Code, OrderID: row.OrderID, Payments: paymentMethodKeys()}
	if row.OrderID != 0 {
		pv.OrderHref = fmt.Sprintf("/orders?id=%d", row.OrderID)
	}
	products, err := s.Products.ListProducts(ctx, row.WorkspaceID)
	if err != nil {
		return SalePreview{}, err
	}
	byID := map[int]domain.Product{}
	for _, p := range products {
		byID[p.ID] = p
	}
	var lines []domain.PriceLine
	for _, l := range d.Lines {
		p, ok := byID[l.ProductID]
		if !ok || p.Status != domain.ProductStatusActive {
			pv.Missing = append(pv.Missing, fmt.Sprintf("%s is not for sale any more; remove it.", l.Name))
			pv.Lines = append(pv.Lines, PreviewLine{ProductID: l.ProductID, Name: l.Name, Quantity: l.Quantity})
			continue
		}
		unit, note := domain.SellPrice(p.Price, p.WholesalePrice, p.Tiers, domain.PriceLevelRetail, l.Quantity)
		lines = append(lines, domain.PriceLine{UnitCents: unit, Quantity: l.Quantity, Tax: p.Tax})
		pl := PreviewLine{ProductID: p.ID, Name: p.Name, Quantity: l.Quantity, Unit: unit, Net: unit * int64(l.Quantity),
			PriceNote: note, StockBefore: p.StockQuantity, StockAfter: p.StockQuantity - l.Quantity}
		if p.MadeToOrder {
			pl.StockAfter = p.StockQuantity
			if p.SoldOut && (row.Status == repository.DraftPending || row.Status == repository.DraftPosting) {
				pv.Missing = append(pv.Missing, p.Name+" is marked sold out.")
			}
		}
		if p.Tax != nil {
			pl.tax = p.Tax.Code()
		}
		if pl.StockAfter < 0 && (row.Status == repository.DraftPending || row.Status == repository.DraftPosting) {
			pv.Missing = append(pv.Missing, fmt.Sprintf("Not enough stock: only %d of %s left.", p.StockQuantity, p.Name))
		}
		pv.Lines = append(pv.Lines, pl)
	}
	if len(d.Lines) == 0 {
		pv.Missing = append(pv.Missing, "Add at least one product.")
	}
	if d.Payment == "" {
		pv.Missing = append(pv.Missing, "Choose how they paid.")
	}
	tax, err := s.Orders.SaleTax(ctx, row.WorkspaceID)
	if err != nil {
		return SalePreview{}, err
	}
	if len(lines) > 0 {
		_, totals, err := domain.PriceSale(lines, domain.Discount{}, tax)
		if err != nil {
			pv.Missing = append(pv.Missing, err.Error())
		} else {
			pv.Subtotal, pv.Tax, pv.Total, pv.TaxIncluded = totals.Subtotal, totals.Tax, totals.Total, tax.Inclusive
		}
	}
	pv.CanConfirm = row.Status == repository.DraftPending && len(pv.Missing) == 0
	pv.Quote = quote(refOf(row), pv)
	return pv, nil
}

// draftRef is the exact draft an approval is for (#913).
type draftRef struct {
	WorkspaceID int
	ID          int
	Version     int
	Hash        string
}

func refOf(row repository.AssistantDraft) draftRef {
	return draftRef{row.WorkspaceID, row.ID, row.Version, repository.DraftHash(row.Payload)}
}

// quote fingerprints what a preview shows and the draft it shows, for
// Approval.Quote.
func quote(d draftRef, pv SalePreview) string {
	h := sha256.New()
	fmt.Fprintf(h, "w%d|d%d|v%d|h%s|%s|", d.WorkspaceID, d.ID, d.Version, d.Hash, pv.Payment)
	lines := slices.Clone(pv.Lines)
	slices.SortFunc(lines, func(a, b PreviewLine) int { return a.ProductID - b.ProductID })
	for _, l := range lines {
		fmt.Fprintf(h, "%d:%d:%d|", l.ProductID, l.Quantity, l.Unit)
		if l.tax != "" {
			fmt.Fprintf(h, "%s|", l.tax)
		}
	}
	fmt.Fprintf(h, "%d|%d|%d", pv.Subtotal, pv.Tax, pv.Total)
	return hex.EncodeToString(h.Sum(nil)[:16])
}

func validPaymentKey(key string) bool {
	for _, k := range paymentMethodKeys() {
		if k == key {
			return true
		}
	}
	return false
}
