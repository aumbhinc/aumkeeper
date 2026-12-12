package repository

import (
	"context"
	"errors"
	"net/mail"
	"strings"
	"time"
	"unicode/utf8"

	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5"
)

// GuestPickup is a trusted server-side command, not an HTTP request model.
// The expected total must come from a confirmed checkout quote.
type GuestPickup struct {
	WorkspaceID   int
	Slug          string
	Name          string
	Email         string
	Phone         string
	Token         string
	ExpectedCents int64
	ExpectedTax   int64
	UnitPrices    []int64
	Items         []domain.OrderItem
}

var ErrGuestPickup = errors.New("invalid guest pickup")
var ErrQuoteChanged = errors.New("checkout total changed")

func (g GuestPickup) validate() error {
	addr, err := mail.ParseAddress(g.Email)
	if g.WorkspaceID <= 0 || g.Slug == "" || len(g.Token) < 32 || len(g.Token) > 64 ||
		strings.TrimSpace(g.Name) == "" || utf8.RuneCountInString(g.Name) > 100 ||
		err != nil || addr.Address != g.Email || len(g.Email) > 254 ||
		strings.TrimSpace(g.Phone) == "" || len(g.Phone) > 40 ||
		g.ExpectedCents < 0 || g.ExpectedCents > 999999999999 || g.ExpectedTax < 0 || g.ExpectedTax > g.ExpectedCents || len(g.UnitPrices) != len(g.Items) || len(g.Items) == 0 || len(g.Items) > 50 {
		return ErrGuestPickup
	}
	seen := map[int]bool{}
	var subtotal int64
	for i, item := range g.Items {
		if g.UnitPrices[i] < 0 || g.UnitPrices[i] > 999999999999 || item.ProductID <= 0 || item.Quantity < 1 || item.Quantity > 100 || item.PackID != 0 || seen[item.ProductID] {
			return ErrGuestPickup
		}
		seen[item.ProductID] = true
		subtotal += g.UnitPrices[i] * int64(item.Quantity)
	}
	if subtotal != g.ExpectedCents-g.ExpectedTax {
		return ErrGuestPickup
	}
	return nil
}

// CreateGuestPickup creates an open unpaid order in one transaction, adding
// a guest customer unless the store already has one with that email.
func CreateGuestPickup(ctx context.Context, db interface {
	Begin(context.Context) (pgx.Tx, error)
}, g GuestPickup) (domain.Order, error) {
	g.Name = strings.TrimSpace(g.Name)
	g.Email = strings.TrimSpace(g.Email)
	g.Phone = strings.TrimSpace(g.Phone)
	if err := g.validate(); err != nil {
		return domain.Order{}, err
	}
	tx, err := db.Begin(ctx)
	if err != nil {
		return domain.Order{}, err
	}
	defer tx.Rollback(ctx)
	var workspace int
	if err := tx.QueryRow(ctx, `SELECT id FROM workspaces WHERE id=$1 FOR UPDATE`, g.WorkspaceID).Scan(&workspace); err != nil {
		return domain.Order{}, err
	}
	var existing int
	err = tx.QueryRow(ctx, `SELECT id FROM orders WHERE workspace_id=$1 AND client_token=$2`, g.WorkspaceID, g.Token).Scan(&existing)
	if err == nil {
		return domain.Order{}, &ErrAlreadyPlaced{ID: existing}
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return domain.Order{}, err
	}
	// A returning customer keeps one record. The email is not verified, so
	// that record is never changed, and what was typed goes on the order.
	// The workspace lock above stops two checkouts adding the same email.
	notes := "Online pickup — pay when the order is ready"
	var customer int
	err = tx.QueryRow(ctx, `SELECT id FROM customers WHERE workspace_id=$1 AND lower(email)=lower($2) ORDER BY id LIMIT 1`, g.WorkspaceID, g.Email).Scan(&customer)
	switch {
	case err == nil:
		notes += "\nMatched to an existing customer by email (not verified). Entered at checkout: " + g.Name + ", " + g.Phone
	case errors.Is(err, pgx.ErrNoRows):
		if err := tx.QueryRow(ctx, `INSERT INTO customers (workspace_id,first_name,email,phone_number,status,price_level) VALUES ($1,$2,$3,$4,'active','retail') RETURNING id`, g.WorkspaceID, g.Name, g.Email, g.Phone).Scan(&customer); err != nil {
			return domain.Order{}, err
		}
	default:
		return domain.Order{}, err
	}
	now := time.Now().UTC()
	o := domain.Order{WorkspaceID: g.WorkspaceID, CustomerID: customer, ClientToken: g.Token, Status: domain.OrderStatusOpen, OrderDate: time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC), Notes: notes}
	for _, item := range g.Items {
		o.Items = append(o.Items, domain.OrderItem{ProductID: item.ProductID, Quantity: item.Quantity})
	}
	o, err = createOrderWithChannel(ctx, tx, o, g.Slug)
	if err != nil {
		return domain.Order{}, err
	}
	if domain.Cents(o.Total) != g.ExpectedCents || domain.Cents(o.Tax) != g.ExpectedTax || len(o.Items) != len(g.Items) {
		return domain.Order{}, ErrQuoteChanged
	}
	for i, item := range o.Items {
		if item.ProductID != g.Items[i].ProductID || item.Quantity != g.Items[i].Quantity || domain.Cents(item.UnitPrice) != g.UnitPrices[i] {
			return domain.Order{}, ErrQuoteChanged
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return domain.Order{}, err
	}
	return o, nil
}
