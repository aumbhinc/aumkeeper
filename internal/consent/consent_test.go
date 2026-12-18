package consent

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	migrations "aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/mail"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5/pgxpool"
)

// sink is the simulated message sink: it records what would be sent.
type sink struct{ sent []mail.Message }

func (s *sink) Send(_ context.Context, m mail.Message) error {
	s.sent = append(s.sent, m)
	return nil
}

type fixture struct {
	ctx   context.Context
	store *Store
	sink  *sink
	gate  *Gate
	ws    domain.Workspace
	other domain.Workspace
	cust  domain.Customer
}

func setup(t *testing.T) fixture {
	t.Helper()
	ctx := context.Background()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := migrations.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "TRUNCATE users, workspaces RESTART IDENTITY CASCADE"); err != nil {
		t.Fatal(err)
	}
	accounts := repository.NewAccountRepository(repository.New(pool))
	mk := func(email string) domain.Workspace {
		u, err := accounts.UpsertUser(ctx, email)
		if err != nil {
			t.Fatal(err)
		}
		ws, err := accounts.CreateWorkspace(ctx, u.ID, "Owner", domain.Workspace{Name: email})
		if err != nil {
			t.Fatal(err)
		}
		return ws
	}
	f := fixture{ctx: ctx, store: &Store{DB: pool}, sink: &sink{}}
	f.ws = mk("consent-a@example.test")
	f.other = mk("consent-b@example.test")
	f.cust, err = repository.NewCustomerRepository(repository.New(pool)).Create(ctx, domain.Customer{
		WorkspaceID: f.ws.ID, FirstName: "Sam", LastName: "Rivera", Email: "sam@example.test", Status: "active",
	})
	if err != nil {
		t.Fatal(err)
	}
	f.gate = &Gate{Store: f.store, Next: f.sink, BaseURL: "https://app.example.test"}
	return f
}

func promo(to string) mail.Message {
	return mail.Message{To: to, Subject: "Sale", Body: "Half price.", Category: mail.Promotional}
}

func TestPromotionalBlockedWithoutConsent(t *testing.T) {
	f := setup(t)
	err := f.gate.Send(f.ctx, f.ws.ID, f.cust.ID, promo("sam@example.test"))
	if !errors.Is(err, ErrNoConsent) || len(f.sink.sent) != 0 {
		t.Fatalf("err = %v, sent = %d; want ErrNoConsent and nothing sent", err, len(f.sink.sent))
	}
}

func TestPromotionalAllowedWithConsent(t *testing.T) {
	f := setup(t)
	rec, err := f.store.Grant(f.ctx, f.ws.ID, f.cust.ID, Email, "counter")
	if err != nil || !rec.Granted || rec.Source != "counter" || rec.GrantedAt == nil {
		t.Fatalf("grant = %+v, %v", rec, err)
	}
	if err := f.gate.Send(f.ctx, f.ws.ID, f.cust.ID, promo("sam@example.test")); err != nil {
		t.Fatal(err)
	}
	if len(f.sink.sent) != 1 || !strings.Contains(f.sink.sent[0].Body, "/unsubscribe/"+rec.Token) {
		t.Fatalf("sent = %+v; want one message with the unsubscribe link", f.sink.sent)
	}
	// Consent covers the customer's own address only.
	if err := f.gate.Send(f.ctx, f.ws.ID, f.cust.ID, promo("someone-else@example.test")); !errors.Is(err, ErrNoConsent) {
		t.Fatalf("other address: err = %v, want ErrNoConsent", err)
	}
}

func TestPromotionalBlockedAfterUnsubscribe(t *testing.T) {
	f := setup(t)
	rec, err := f.store.Grant(f.ctx, f.ws.ID, f.cust.ID, Email, "checkout")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.Unsubscribe(f.ctx, rec.Token); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Unsubscribe(f.ctx, rec.Token); err != nil {
		t.Fatalf("repeat unsubscribe: %v", err)
	}
	if err := f.gate.Send(f.ctx, f.ws.ID, f.cust.ID, promo("sam@example.test")); !errors.Is(err, ErrNoConsent) || len(f.sink.sent) != 0 {
		t.Fatalf("err = %v, sent = %d; want blocked", err, len(f.sink.sent))
	}
	got, err := f.store.Get(f.ctx, f.ws.ID, f.cust.ID, Email)
	if err != nil || got.Granted || got.WithdrawnAt == nil {
		t.Fatalf("record = %+v, %v; want withdrawn with a timestamp", got, err)
	}
	if err := f.store.Unsubscribe(f.ctx, "no-such-token"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown token: %v", err)
	}
	// Agreeing again restores sending.
	if _, err := f.store.Grant(f.ctx, f.ws.ID, f.cust.ID, Email, "staff"); err != nil {
		t.Fatal(err)
	}
	if err := f.gate.Send(f.ctx, f.ws.ID, f.cust.ID, promo("sam@example.test")); err != nil {
		t.Fatalf("after re-grant: %v", err)
	}
}

func TestTransactionalUnaffected(t *testing.T) {
	f := setup(t)
	tx := mail.Message{To: "sam@example.test", Subject: "Order ready", Body: "Ready.", Category: mail.Transactional}
	untagged := mail.Message{To: "sam@example.test", Subject: "Receipt", Body: "Thanks."}
	check := func(label string) {
		t.Helper()
		before := len(f.sink.sent)
		for _, m := range []mail.Message{tx, untagged} {
			if err := f.gate.Send(f.ctx, f.ws.ID, f.cust.ID, m); err != nil {
				t.Fatalf("%s: %v", label, err)
			}
		}
		if len(f.sink.sent)-before != 2 {
			t.Fatalf("%s: sent %d, want 2", label, len(f.sink.sent)-before)
		}
		for _, m := range f.sink.sent[before:] {
			if strings.Contains(m.Body, "unsubscribe") {
				t.Fatalf("%s: transactional body was changed: %q", label, m.Body)
			}
		}
	}
	check("no consent recorded")
	rec, err := f.store.Grant(f.ctx, f.ws.ID, f.cust.ID, Email, "counter")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.Unsubscribe(f.ctx, rec.Token); err != nil {
		t.Fatal(err)
	}
	check("after unsubscribe")
}

func TestConsentIsPerWorkspace(t *testing.T) {
	f := setup(t)
	// A workspace cannot record consent for another workspace's customer.
	if _, err := f.store.Grant(f.ctx, f.other.ID, f.cust.ID, Email, "counter"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("grant across workspaces: %v, want ErrNotFound", err)
	}
	if _, err := f.store.Grant(f.ctx, f.ws.ID, f.cust.ID, Email, "counter"); err != nil {
		t.Fatal(err)
	}
	// The other workspace cannot send to, read or withdraw that consent.
	if err := f.gate.Send(f.ctx, f.other.ID, f.cust.ID, promo("sam@example.test")); !errors.Is(err, ErrNoConsent) {
		t.Fatalf("send across workspaces: %v, want ErrNoConsent", err)
	}
	if _, err := f.store.Get(f.ctx, f.other.ID, f.cust.ID, Email); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get across workspaces: %v", err)
	}
	if err := f.store.Withdraw(f.ctx, f.other.ID, f.cust.ID, Email); !errors.Is(err, ErrNotFound) {
		t.Fatalf("withdraw across workspaces: %v", err)
	}
	if err := f.gate.Send(f.ctx, f.ws.ID, f.cust.ID, promo("sam@example.test")); err != nil {
		t.Fatalf("own workspace still allowed: %v", err)
	}
}

func TestBadInput(t *testing.T) {
	f := setup(t)
	if _, err := f.store.Grant(f.ctx, f.ws.ID, f.cust.ID, Email, "  "); !errors.Is(err, ErrBadInput) {
		t.Fatalf("empty source: %v", err)
	}
	if _, err := f.store.Grant(f.ctx, f.ws.ID, f.cust.ID, Channel("fax"), "counter"); !errors.Is(err, ErrBadInput) {
		t.Fatalf("bad channel: %v", err)
	}
	if err := f.gate.Send(f.ctx, f.ws.ID, f.cust.ID, mail.Message{To: "sam@example.test", Category: "marketing"}); !errors.Is(err, ErrBadInput) {
		t.Fatalf("unknown category: %v", err)
	}
}
