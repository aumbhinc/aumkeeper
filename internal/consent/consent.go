// Package consent records whether a customer agreed to promotional messages
// and keeps promotional email from going out without that agreement (#812).
//
// Transactional messages (order status, receipts, invoices, case replies)
// never need consent and are passed straight through. The default for every
// customer, including those that existed before this package, is no
// consent: a customer receives promotional messages only after a person
// records their agreement with Grant.
package consent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"aumkeeper/internal/mail"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Channel is a way of reaching a customer.
type Channel string

const (
	Email Channel = "email"
	SMS   Channel = "sms"
)

var (
	// ErrNotFound: no such customer in the workspace, or no such token.
	ErrNotFound = errors.New("consent: not found")
	// ErrNoConsent: the customer has not agreed to promotional messages, or
	// has withdrawn.
	ErrNoConsent = errors.New("consent: no promotional consent")
	// ErrBadInput: a missing source, an unknown channel or category.
	ErrBadInput = errors.New("consent: bad input")
)

// Record is one customer's permission for one channel.
type Record struct {
	CustomerID  int
	WorkspaceID int
	Channel     Channel
	Granted     bool
	Source      string
	GrantedAt   *time.Time
	WithdrawnAt *time.Time
	Token       string
}

// Store keeps consent records. Every method is scoped to a workspace.
type Store struct {
	DB *pgxpool.Pool
}

func validChannel(c Channel) bool { return c == Email || c == SMS }

func newToken() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// Grant records that the customer agreed to promotional messages on a
// channel, from source (for example "counter" or "checkout"). It replaces an
// earlier withdrawal, because the customer has agreed again. ErrNotFound if
// the customer is not in the workspace.
func (s *Store) Grant(ctx context.Context, workspaceID, customerID int, ch Channel, source string) (Record, error) {
	source = strings.TrimSpace(source)
	if source == "" || !validChannel(ch) {
		return Record{}, ErrBadInput
	}
	tok, err := newToken()
	if err != nil {
		return Record{}, fmt.Errorf("consent token: %w", err)
	}
	var r Record
	err = s.DB.QueryRow(ctx, `
		INSERT INTO customer_contact_consent
			(customer_id, workspace_id, channel, status, source, granted_at, unsubscribe_token)
		SELECT c.id, c.workspace_id, $3, 'granted', $4, NOW(), $5
		FROM customers c WHERE c.id = $2 AND c.workspace_id = $1
		ON CONFLICT (customer_id, channel) DO UPDATE
			SET status = 'granted', source = EXCLUDED.source, granted_at = NOW(),
			    withdrawn_at = NULL, updated_at = NOW()
		RETURNING customer_id, workspace_id, channel, status = 'granted', source,
			granted_at, withdrawn_at, unsubscribe_token`,
		workspaceID, customerID, string(ch), source, tok,
	).Scan(&r.CustomerID, &r.WorkspaceID, &r.Channel, &r.Granted, &r.Source, &r.GrantedAt, &r.WithdrawnAt, &r.Token)
	if errors.Is(err, pgx.ErrNoRows) {
		return Record{}, ErrNotFound
	}
	if err != nil {
		return Record{}, fmt.Errorf("grant consent: %w", err)
	}
	return r, nil
}

// Withdraw records that the customer no longer agrees. It takes effect on
// the next send. A customer who never agreed has nothing to withdraw
// (ErrNotFound).
func (s *Store) Withdraw(ctx context.Context, workspaceID, customerID int, ch Channel) error {
	tag, err := s.DB.Exec(ctx, `
		UPDATE customer_contact_consent
		SET status = 'withdrawn', withdrawn_at = NOW(), updated_at = NOW()
		WHERE workspace_id = $1 AND customer_id = $2 AND channel = $3`,
		workspaceID, customerID, string(ch))
	if err != nil {
		return fmt.Errorf("withdraw consent: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// Unsubscribe withdraws the consent that token belongs to. Repeating it is
// harmless. ErrNotFound for an unknown token.
func (s *Store) Unsubscribe(ctx context.Context, token string) error {
	if token == "" {
		return ErrNotFound
	}
	tag, err := s.DB.Exec(ctx, `
		UPDATE customer_contact_consent
		SET status = 'withdrawn',
		    withdrawn_at = CASE WHEN status = 'withdrawn' THEN withdrawn_at ELSE NOW() END,
		    updated_at = NOW()
		WHERE unsubscribe_token = $1`, token)
	if err != nil {
		return fmt.Errorf("unsubscribe: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// Get returns the customer's record for a channel, or ErrNotFound when
// nothing was ever recorded (which means no consent).
func (s *Store) Get(ctx context.Context, workspaceID, customerID int, ch Channel) (Record, error) {
	var r Record
	err := s.DB.QueryRow(ctx, `
		SELECT customer_id, workspace_id, channel, status = 'granted', source,
		       granted_at, withdrawn_at, unsubscribe_token
		FROM customer_contact_consent
		WHERE workspace_id = $1 AND customer_id = $2 AND channel = $3`,
		workspaceID, customerID, string(ch),
	).Scan(&r.CustomerID, &r.WorkspaceID, &r.Channel, &r.Granted, &r.Source, &r.GrantedAt, &r.WithdrawnAt, &r.Token)
	if errors.Is(err, pgx.ErrNoRows) {
		return Record{}, ErrNotFound
	}
	if err != nil {
		return Record{}, fmt.Errorf("get consent: %w", err)
	}
	return r, nil
}

// UnsubscribePath is the public page that withdraws consent.
func UnsubscribePath(token string) string { return "/unsubscribe/" + token }

// Gate sends customer messages and enforces consent. Transactional messages
// go straight to Next. A promotional message is sent only when the customer
// has granted email consent that has not been withdrawn, and only to the
// customer's own email address. It gets an unsubscribe link appended.
type Gate struct {
	Store   *Store
	Next    mail.Mailer
	BaseURL string
}

// Send sends m to a customer of workspaceID. It returns ErrNoConsent when a
// promotional message is refused.
func (g *Gate) Send(ctx context.Context, workspaceID, customerID int, m mail.Message) error {
	switch m.Category {
	case "", mail.Transactional:
		return g.Next.Send(ctx, m)
	case mail.Promotional:
	default:
		return ErrBadInput
	}
	var email, token string
	var granted bool
	err := g.Store.DB.QueryRow(ctx, `
		SELECT c.email, k.status = 'granted', k.unsubscribe_token
		FROM customers c
		JOIN customer_contact_consent k
		  ON k.customer_id = c.id AND k.workspace_id = c.workspace_id AND k.channel = 'email'
		WHERE c.id = $2 AND c.workspace_id = $1`,
		workspaceID, customerID,
	).Scan(&email, &granted, &token)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNoConsent
	}
	if err != nil {
		return fmt.Errorf("check consent: %w", err)
	}
	if !granted || email == "" || !strings.EqualFold(strings.TrimSpace(m.To), email) {
		return ErrNoConsent
	}
	m.Body = strings.TrimRight(m.Body, "\n") + "\n\nTo stop these messages, open: " +
		strings.TrimRight(g.BaseURL, "/") + UnsubscribePath(token) + "\n"
	return g.Next.Send(ctx, m)
}
