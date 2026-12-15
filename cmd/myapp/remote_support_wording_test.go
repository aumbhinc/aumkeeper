package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// There is no remote support request or consent step yet (#730), so the
// Billing page may list it under Intelligent only as by request, with the
// owner's consent and subject to availability, and never as something
// included without those words. The wording comes from the shared plan
// catalog (domain.RemoteSupportLine).
func TestBillingPageWordsRemoteSupportAsByRequest(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_remote_wording")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	svc := services.NewBillingService(repository.NewSubscriptionRepository(repos), nil, services.BillingConfig{})
	h := handlers.NewBillingHandler(render.NewRenderer(loadTemplates(t), false), svc).
		WithEntitlements(services.NewEntitlementService(repository.NewEntitlementRepository(repos)))
	shop := newAccount(t, ctx, pool, "remote-wording@example.test")
	shop.Role = domain.RoleOwner
	rec := httptest.NewRecorder()
	asAccount(shop, h).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/billing", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("billing page: status %d", rec.Code)
	}
	body := rec.Body.String()
	// html/template escapes the apostrophe, so compare with it escaped.
	line := strings.ReplaceAll(domain.RemoteSupportLine, "'", "&#39;")
	if strings.Count(body, line) != 1 {
		t.Fatalf("Billing page should list remote support once, as %q", domain.RemoteSupportLine)
	}
	for _, need := range []string{"by request", "consent", "subject to availability"} {
		if !strings.Contains(line, need) {
			t.Errorf("wording %q lacks %q", line, need)
		}
	}
}
