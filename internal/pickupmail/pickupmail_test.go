package pickupmail

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/textproto"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/mail"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestClassify(t *testing.T) {
	for name, tt := range map[string]struct {
		err    error
		status string
	}{
		"accepted":         {nil, repository.PickupMailAccepted},
		"not configured":   {mail.ErrNotConfigured, repository.PickupMailFailed},
		"mailbox full 452": {fmt.Errorf("smtp send: %w", &textproto.Error{Code: 452, Msg: "try later"}), repository.PickupMailPending},
		"no such user 550": {fmt.Errorf("smtp send: %w", &textproto.Error{Code: 550, Msg: "no"}), repository.PickupMailFailed},
		"dial refused":     {fmt.Errorf("smtp dial: %w", &net.OpError{Op: "dial", Err: errors.New("refused")}), repository.PickupMailPending},
		"timeout mid-send": {fmt.Errorf("smtp send: %w", context.DeadlineExceeded), repository.PickupMailFailed},
	} {
		if got := Classify(tt.err); got.Status != tt.status {
			t.Errorf("%s: %+v, want %s", name, got, tt.status)
		}
	}
	if got := Classify(fmt.Errorf("smtp send: %w", context.DeadlineExceeded)); got.Reason != "unconfirmed" {
		t.Errorf("uncertain send reason = %q", got.Reason)
	}
}

func TestRetryDelayIsBounded(t *testing.T) {
	prev := time.Duration(0)
	for n := 1; n <= 10; n++ {
		d := repository.PickupMailRetryDelay(n)
		if d < prev || d > 4*time.Hour {
			t.Fatalf("attempt %d: delay %v after %v", n, d, prev)
		}
		prev = d
	}
}

func TestComposeDropsStaleEmails(t *testing.T) {
	base := repository.PickupMail{
		OrderID: 7, Number: 7, Recipient: "ana@example.test", StoreName: "Corner", Slug: "corner",
		CustomerName: "Ana Lee", CustomerPhone: "555-0100", CheckoutEmail: "ana@example.test",
		TotalCents: 1250, Lines: []repository.PickupStatusLine{{Name: "Coffee", Quantity: 1, TotalCents: 1250}},
	}
	for _, tt := range []struct {
		event, status, stage string
		send                 bool
	}{
		{repository.PickupEventReceived, domain.OrderStatusOpen, "new", true},
		{repository.PickupEventReceived, domain.OrderStatusCancelled, "new", false},
		{repository.PickupEventStoreReceived, domain.OrderStatusOpen, "new", true},
		{repository.PickupEventReady, domain.OrderStatusOpen, "ready", true},
		{repository.PickupEventReady, domain.OrderStatusOpen, "preparing", false},
		{repository.PickupEventReady, domain.OrderStatusCancelled, "ready", false},
		{repository.PickupEventCancelled, domain.OrderStatusCancelled, "new", true},
		{repository.PickupEventCancelled, domain.OrderStatusOpen, "new", false},
		{repository.PickupEventCollected, domain.OrderStatusFulfilled, "collected", true},
		{repository.PickupEventCollected, domain.OrderStatusOpen, "ready", false},
	} {
		m := base
		m.Event, m.OrderStatus, m.Stage = tt.event, tt.status, tt.stage
		msg, ok := Compose(m, "https://app.test", "")
		if ok != tt.send {
			t.Errorf("%s while %s/%s: send = %t, want %t", tt.event, tt.status, tt.stage, ok, tt.send)
		}
		if ok && (msg.To != m.Recipient || !strings.Contains(msg.Subject, "ORD-0007")) {
			t.Errorf("%s: %+v", tt.event, msg)
		}
		if ok && tt.event != repository.PickupEventStoreReceived && strings.Contains(msg.Body, "Ana Lee") {
			t.Errorf("%s: a customer email repeats what was typed at checkout", tt.event)
		}
	}
}

func TestComposeLinks(t *testing.T) {
	m := repository.PickupMail{Event: repository.PickupEventReceived, OrderStatus: domain.OrderStatusOpen, Number: 3, Recipient: "a@example.test", StoreName: "Corner", Slug: "corner"}
	first, _ := Compose(m, "https://app.test", "https://app.test/shop/corner/order?t=secret")
	if !strings.Contains(first.Body, "order?t=secret") {
		t.Error("the first confirmation lacks the private link")
	}
	retry, _ := Compose(m, "https://app.test/", "")
	if strings.Contains(retry.Body, "?t=") || !strings.Contains(retry.Body, "https://app.test/shop/corner/order ") {
		t.Errorf("a retried confirmation should point to link recovery: %q", retry.Body)
	}
}

// The customer's emails carry the pickup location saved at checkout, and
// orders placed before that snapshot existed still compose.
func TestComposeIncludesPickupSnapshot(t *testing.T) {
	m := repository.PickupMail{
		Number: 7, StoreName: "Corner Shop", Recipient: "c@example.com",
		OrderStatus: domain.OrderStatusOpen, Stage: "ready",
		Pickup: &domain.PickupDetails{Address: "12 Main St", Instructions: "Ring the side bell"},
	}
	for _, event := range []string{repository.PickupEventReceived, repository.PickupEventReady} {
		m.Event = event
		msg, ok := Compose(m, "https://example.com", "")
		if !ok || !strings.Contains(msg.Body, "Pickup address: 12 Main St") || !strings.Contains(msg.Body, "Arrival instructions: Ring the side bell") {
			t.Errorf("%s: ok=%v body=%q", event, ok, msg.Body)
		}
		m.Pickup = nil
		if msg, ok := Compose(m, "https://example.com", ""); !ok || strings.Contains(msg.Body, "Pickup address") {
			t.Errorf("%s without snapshot: ok=%v body=%q", event, ok, msg.Body)
		}
		m.Pickup = &domain.PickupDetails{Address: "12 Main St", Instructions: "Ring the side bell"}
	}
}

// A name stored before checkout refused line breaks must not let the shopper
// add a second "See it:" line to the owner's alert.
func TestComposeStoreAlertKeepsCustomerTextOnItsLine(t *testing.T) {
	m := repository.PickupMail{
		Event: repository.PickupEventStoreReceived, OrderStatus: domain.OrderStatusOpen,
		OrderID: 9, Number: 9, Recipient: "owner@example.test", StoreName: "Corner", Slug: "corner",
		CustomerName:  "Eve\r\n\r\nSee it: http://evil.example/login",
		CustomerPhone: "555-0100\nSee it: http://evil.example/phone",
		CheckoutEmail: "eve@example.test",
		TotalCents:    1250, Lines: []repository.PickupStatusLine{{Name: "Coffee", Quantity: 1, TotalCents: 1250}},
	}
	msg, ok := Compose(m, "https://app.test", "")
	if !ok {
		t.Fatal("the store alert was dropped")
	}
	var seen []string
	for _, line := range strings.Split(msg.Body, "\n") {
		if strings.HasPrefix(line, "See it:") {
			seen = append(seen, line)
		}
	}
	if len(seen) != 1 || seen[0] != "See it: https://app.test/orders?id=9" {
		t.Errorf("See it lines = %q in %q", seen, msg.Body)
	}
	if strings.Contains(msg.Body, "\r") {
		t.Errorf("a carriage return reached the body: %q", msg.Body)
	}
}

// An order the store never confirmed says so, not that the store cancelled it (#527).
func TestComposeExpiredOrderSaysStoreDidNotConfirm(t *testing.T) {
	m := repository.PickupMail{
		Event: repository.PickupEventCancelled, OrderStatus: domain.OrderStatusCancelled, Stage: "declined",
		Number: 7, StoreName: "Corner", Recipient: "c@example.com", Expired: true,
	}
	msg, ok := Compose(m, "https://example.com", "")
	if !ok || !strings.Contains(msg.Body, "did not confirm your pickup order") || strings.Contains(msg.Body, "cancelled your pickup order") {
		t.Errorf("expired: ok=%v body=%q", ok, msg.Body)
	}
	m.Expired = false
	msg, _ = Compose(m, "https://example.com", "")
	if !strings.Contains(msg.Body, "cancelled your pickup order") {
		t.Errorf("staff decline wording changed: %q", msg.Body)
	}
}

// With no verified owner email the new-order alert is dropped, never sent
// to some other address (#1281).
func TestComposeStoreAlertNeedsRecipient(t *testing.T) {
	m := repository.PickupMail{
		Event: repository.PickupEventStoreReceived, OrderStatus: domain.OrderStatusOpen,
		OrderID: 3, Number: 3, StoreName: "Corner", StoreReplyTo: "public@example.test", CheckoutEmail: "c@example.test",
	}
	if msg, ok := Compose(m, "https://app.test", ""); ok {
		t.Fatalf("alert with no recipient was composed for %q", msg.To)
	}
	m.Recipient = "owner@example.test"
	if msg, ok := Compose(m, "https://app.test", ""); !ok || msg.To != "owner@example.test" {
		t.Fatalf("verified owner alert: ok=%v to=%q", ok, msg.To)
	}
}

// TestComposeQuoteAlert (privacy hold on #1221, unchanged by #1311): a fixed
// subject and a sign-in link to the inbox, with none of the customer's
// details and no Reply-To; with no verified owner email nothing is composed.
func TestComposeQuoteAlert(t *testing.T) {
	m := repository.PickupMail{Event: repository.PickupEventQuoteReceived, InquiryID: 41, StoreReplyTo: "public@example.test"}
	if msg, ok := Compose(m, "https://aumkeeper.test/", ""); ok {
		t.Fatalf("alert with no recipient was composed for %q", msg.To)
	}
	m.Recipient = "owner@example.test"
	msg, ok := Compose(m, "https://aumkeeper.test/", "")
	if !ok || msg.To != "owner@example.test" || msg.ReplyTo != "" || msg.FromName != "" || msg.Subject != "New quote request" {
		t.Fatalf("ok=%v %+v", ok, msg)
	}
	want := "A customer sent a quote request through your online store.\n\n" +
		"Sign in to read it and reply:\nhttps://aumkeeper.test/online-store/inquiries\n\n" +
		"Nothing was ordered or charged.\n"
	if msg.Body != want {
		t.Fatalf("body changed:\n%s", msg.Body)
	}
}

// TestErrKindHidesErrorText: a log line names the kind of failure, never
// the error's text.
func TestErrKindHidesErrorText(t *testing.T) {
	for err, want := range map[error]string{
		context.DeadlineExceeded: "timeout",
		fmt.Errorf("lookup: %w", &pgconn.PgError{Code: "57014", Message: "owner@example.test"}): "database error 57014",
		errors.New("owner@example.test"): "*errors.errorString",
	} {
		if got := errKind(err); got != want {
			t.Errorf("errKind(%v) = %q, want %q", err, got, want)
		}
	}
}

// #1302: the store's new-order email carries the customer's note; the
// customer's own confirmation does not, and an order without one is as before.
func TestComposeStoreEmailCarriesCustomerNote(t *testing.T) {
	m := repository.PickupMail{
		OrderID: 7, Number: 7, Recipient: "owner@example.test", StoreName: "Corner", Slug: "corner", OrderStatus: domain.OrderStatusOpen, Stage: "new",
		CustomerName: "Ana Lee", CustomerPhone: "555-0100", CheckoutEmail: "ana@example.test",
		Notes: "Online pickup — pay when the order is ready\nCustomer note: No onions, extra napkins\nPickup time: 5:00 PM (store time)",
	}
	m.Event = repository.PickupEventStoreReceived
	store, _ := Compose(m, "https://app.test", "")
	if !strings.Contains(store.Body, "Phone: 555-0100\nNote from the customer: No onions, extra napkins\n") {
		t.Errorf("store email: %q", store.Body)
	}
	m.Event, m.Recipient = repository.PickupEventReceived, "ana@example.test"
	if own, _ := Compose(m, "https://app.test", ""); strings.Contains(own.Body, "No onions") {
		t.Errorf("customer email repeats the note: %q", own.Body)
	}
	m.Event, m.Notes = repository.PickupEventStoreReceived, "Online pickup — pay when the order is ready"
	if plainOrder, _ := Compose(m, "https://app.test", ""); strings.Contains(plainOrder.Body, "Note from the customer") || !strings.Contains(plainOrder.Body, "Phone: 555-0100\n\n") {
		t.Errorf("store email without a note: %q", plainOrder.Body)
	}
}
