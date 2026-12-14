package services

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/mail"
)

type captureMailer struct {
	sent []mail.Message
	err  error
}

func (m *captureMailer) Send(_ context.Context, msg mail.Message) error {
	if m.err != nil {
		return m.err
	}
	m.sent = append(m.sent, msg)
	return nil
}

func catalogFixture(t *testing.T) (*CatalogService, *fakeCustomerRepo, *captureMailer) {
	t.Helper()
	now := time.Date(2026, 12, 8, 15, 0, 0, 0, time.UTC)
	products := &fakeProductRepo{created: []domain.Product{
		{ID: 1, WorkspaceID: 1, SKU: "LAT-OAT", Name: "Oat Latte", Description: "Espresso with steamed oat milk. " + strings.Repeat("Smooth and creamy. ", 20), Category: "Drinks", Unit: "cup", Price: 4.5, StockQuantity: 30, Status: "active", ImageUpdatedAt: &now},
		{ID: 2, WorkspaceID: 1, SKU: "BRD", Name: "Crème brûlée loaf", Category: "Bakery", Unit: "each", Price: 1234.5, StockQuantity: 0, Status: "active"},
		{ID: 3, WorkspaceID: 1, SKU: "OLD", Name: "Old mug", Category: "Drinks", Price: 9, StockQuantity: 4, Status: "inactive"},
	}}
	products.images = map[int]domain.ProductImage{1: {ProductID: 1, WorkspaceID: 1, ContentType: "image/png", Data: encodedPNG(t, 900, 600)}}
	customers := &fakeCustomerRepo{created: []domain.Customer{
		{ID: 1, WorkspaceID: 1, FirstName: "Ann", LastName: "Lee", Email: "ann@example.com", Status: "active"},
		{ID: 2, WorkspaceID: 1, Company: "No Email Co", Status: "active"},
		{ID: 3, WorkspaceID: 1, Company: "Gone Co", Email: "gone@example.com", Status: "inactive"},
		{ID: 4, WorkspaceID: 2, Company: "Other WS", Email: "x@example.com", Status: "active"},
	}}
	m := &captureMailer{}
	svc := NewCatalogService(products, NewCustomerService(customers), m, time.UTC)
	svc.now = func() time.Time { return now }
	return svc, customers, m
}

func encodedPNG(t *testing.T, w, h int) []byte { return encoded(t, "png", w, h) }

func TestBuildCatalog(t *testing.T) {
	svc, _, _ := catalogFixture(t)
	ctx := context.Background()

	cat, err := svc.Build(ctx, 1, "Rivera Coffee", CatalogOptions{IncludeOutOfStock: true, ShowStock: true})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(cat.PDF, []byte("%PDF-")) || cat.Products != 2 {
		t.Fatalf("got %d products, %d bytes", cat.Products, len(cat.PDF))
	}
	if cat.FileName != "rivera-coffee-catalog-2026-12-08.pdf" {
		t.Errorf("file name %q", cat.FileName)
	}
	if got := bytes.Count(cat.PDF, []byte("/URI (https://aumkeeper.com/#start)")); got != 1 {
		t.Errorf("want one AumKeeper trial link, got %d", got)
	}

	// Out-of-stock products are left out unless asked for; category filters.
	if cat, _ := svc.Build(ctx, 1, "R", CatalogOptions{}); cat.Products != 1 {
		t.Errorf("without out-of-stock: %d products", cat.Products)
	}
	if cat, _ := svc.Build(ctx, 1, "R", CatalogOptions{Category: "bakery", IncludeOutOfStock: true}); cat.Products != 1 {
		t.Errorf("bakery: %d products", cat.Products)
	}
	if _, err := svc.Build(ctx, 1, "R", CatalogOptions{Category: "Toys"}); !errors.Is(err, ErrCatalogEmpty) {
		t.Errorf("empty: %v", err)
	}
	if _, err := svc.Build(ctx, 2, "R", CatalogOptions{}); !errors.Is(err, ErrCatalogEmpty) {
		t.Errorf("other workspace must get none of workspace 1's products: %v", err)
	}
}

func TestRenderCatalogTrialFooter(t *testing.T) {
	items := make([]domain.Product, 7)
	for i := range items {
		items[i] = domain.Product{Name: "Coffee", Price: 12}
	}
	data, err := renderCatalog("Rivera Coffee", CatalogOptions{}, items, nil, time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte("/Count 2")) {
		t.Fatal("expected a two-page catalog")
	}
	if got := bytes.Count(data, []byte("/URI (https://aumkeeper.com/#start)")); got != 1 {
		t.Errorf("want one trial link across both pages, got %d", got)
	}
}

func TestSendCatalog(t *testing.T) {
	svc, _, m := catalogFixture(t)
	ctx := context.Background()
	req := SendRequest{WorkspaceID: 1, Business: "Rivera Coffee", ReplyTo: "owner@rivera.example", CustomerID: 1, Message: "Our winter menu is here!"}

	c, cat, err := svc.Send(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if c.Email != "ann@example.com" || len(m.sent) != 1 {
		t.Fatalf("sent %d to %q", len(m.sent), c.Email)
	}
	msg := m.sent[0]
	if msg.To != "ann@example.com" || msg.ReplyTo != "owner@rivera.example" || msg.Subject != "Rivera Coffee product catalog" || msg.FromName != "Rivera Coffee via AumKeeper" {
		t.Errorf("headers: %+v", msg)
	}
	for _, want := range []string{"Hi Ann,", "Our winter menu is here!", "1 product"} {
		if !strings.Contains(msg.Body, want) {
			t.Errorf("body missing %q:\n%s", want, msg.Body)
		}
	}
	if len(msg.Attachments) != 1 || msg.Attachments[0].Name != cat.FileName || !bytes.HasPrefix(msg.Attachments[0].Data, []byte("%PDF")) {
		t.Error("PDF not attached")
	} else if !bytes.Equal(msg.Attachments[0].Data, cat.PDF) {
		t.Error("attachment must be the same branded PDF returned by Send")
	}

	for name, tc := range map[string]struct {
		id   int
		want error
	}{
		"no email":        {2, ErrNoCustomerEmail},
		"inactive":        {3, ErrCustomerInactive},
		"other workspace": {4, ErrCustomerNotFound},
		"missing":         {99, ErrCustomerNotFound},
	} {
		r := req
		r.CustomerID = tc.id
		if _, _, err := svc.Send(ctx, r); !errors.Is(err, tc.want) {
			t.Errorf("%s: want %v, got %v", name, tc.want, err)
		}
	}

	m.err = mail.ErrNotConfigured
	if _, _, err := svc.Send(ctx, req); !errors.Is(err, ErrCatalogMailOff) {
		t.Errorf("mail off: %v", err)
	}
}

func TestSendCatalogRateLimit(t *testing.T) {
	svc, _, m := catalogFixture(t)
	req := SendRequest{WorkspaceID: 1, Business: "R", CustomerID: 1}
	for i := 0; i < CatalogEmailsPerHour; i++ {
		if _, _, err := svc.Send(context.Background(), req); err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
	}
	if _, _, err := svc.Send(context.Background(), req); !errors.Is(err, ErrCatalogRateLimit) {
		t.Fatalf("want rate limit, got %v", err)
	}
	if len(m.sent) != CatalogEmailsPerHour {
		t.Errorf("sent %d", len(m.sent))
	}
	// An hour later it is allowed again.
	later := svc.now().Add(61 * time.Minute)
	svc.now = func() time.Time { return later }
	if _, _, err := svc.Send(context.Background(), req); err != nil {
		t.Errorf("after an hour: %v", err)
	}
}

func TestMoneyAndSlug(t *testing.T) {
	for v, want := range map[float64]string{0: "$0.00", 4.5: "$4.50", 1234.5: "$1,234.50", 1234567.891: "$1,234,567.89"} {
		if got := money(v); got != want {
			t.Errorf("money(%v) = %q", v, got)
		}
	}
	for in, want := range map[string]string{"Rivera Coffee": "rivera-coffee", "  Café & Co.  ": "caf-co", "../etc": "etc", "": "product"} {
		if got := fileSlug(in); got != want {
			t.Errorf("fileSlug(%q) = %q", in, got)
		}
	}
}

// sharedLimit stands in for the database-backed limiter that every app
// machine shares: one count per key, whichever machine asks.
type sharedLimit struct {
	limit int
	hits  map[string]int
}

func (l *sharedLimit) Allow(key string) bool {
	l.hits[key]++
	return l.hits[key] <= l.limit
}

// With two app machines (#607) a workspace still gets one hourly catalog
// email limit, not one per machine.
func TestSendCatalogLimitIsSharedAcrossMachines(t *testing.T) {
	shared := &sharedLimit{limit: CatalogEmailsPerHour, hits: map[string]int{}}
	first, _, m1 := catalogFixture(t)
	second, _, m2 := catalogFixture(t)
	first.Limit, second.Limit = shared, shared
	req := SendRequest{WorkspaceID: 1, Business: "R", CustomerID: 1}
	for i := 0; i < CatalogEmailsPerHour; i++ {
		svc := first
		if i%2 == 1 {
			svc = second
		}
		if _, _, err := svc.Send(context.Background(), req); err != nil {
			t.Fatalf("send %d: %v", i, err)
		}
	}
	for name, svc := range map[string]*CatalogService{"first": first, "second": second} {
		if _, _, err := svc.Send(context.Background(), req); !errors.Is(err, ErrCatalogRateLimit) {
			t.Errorf("%s machine: want the shared limit, got %v", name, err)
		}
	}
	if got := len(m1.sent) + len(m2.sent); got != CatalogEmailsPerHour {
		t.Errorf("sent %d emails across machines, want %d", got, CatalogEmailsPerHour)
	}
	if shared.hits["1"] == 0 {
		t.Error("the shared limiter should be keyed by workspace ID")
	}
}
