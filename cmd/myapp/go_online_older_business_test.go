package main

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/success"
)

// The Go online steps record a business going online whatever its age, as
// they always have. The other publishing pages don't, for a business from
// before they were tracked (#1671).
func TestGoOnlineRecordsAnOlderBusiness(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	const origin = "https://app.test"
	t.Setenv("BASE_URL", origin)
	t.Setenv("APP_ENV", "production")
	t.Setenv("STOREFRONT_BASE_DOMAIN", "")
	t.Setenv("ADMIN_EMAILS", "")
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_go_online_older")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	mailer := &captureMailer{}
	app := secureHandler(buildRoutesWithMailer(render.NewRenderer(loadTemplates(t), false), pool, mailer), false)
	owner := &browser{t: t, app: app, cookies: map[string]string{}}
	owner.expect(http.MethodPost, "/auth/start", url.Values{"email": {"older@example.test"}}, "/auth/check-email", "", "")
	token := regexp.MustCompile(regexp.QuoteMeta(origin+"/auth/verify?token=") + `([^\s]+)`).FindStringSubmatch(mailer.sent[len(mailer.sent)-1].Body)
	if token == nil {
		t.Fatal("sign-in email has no link")
	}
	owner.expect(http.MethodPost, "/auth/verify", url.Values{"token": {token[1]}}, "/onboarding", "", "")
	owner.expect(http.MethodPost, "/onboarding", url.Values{"quick": {"1"}, "businessName": {"Old Bakery"}}, handlers.GoOnlinePhotoPath, "", "")

	var ws, user int
	if err := pool.QueryRow(ctx, `UPDATE workspaces SET created_at = '2026-01-05' RETURNING id, created_by`).Scan(&ws, &user); err != nil {
		t.Fatal(err)
	}
	// The product page and the store switch.
	p, err := repository.NewProductRepository(repository.New(pool)).Create(ctx, domain.Product{WorkspaceID: ws, SKU: "BUN", Name: "Bun",
		Price: 3, Status: domain.ProductStatusActive}, domain.User{ID: user})
	if err != nil {
		t.Fatal(err)
	}
	if err := repository.SaveStorefront(ctx, pool, ws, repository.Storefront{WorkspaceID: ws, Slug: "old-bakery", DisplayName: "Old Bakery"}); err != nil {
		t.Fatal(err)
	}
	if err := repository.SaveOnlinePublishing(ctx, pool, ws, p.ID, repository.OnlinePublishing{Published: true, PriceCents: 300, Pickup: true}); err != nil {
		t.Fatal(err)
	}
	if err := repository.SetStorefrontLive(ctx, pool, ws, true); err != nil {
		t.Fatal(err)
	}
	var events int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM growth_conversion_events WHERE workspace_id = $1 AND event_type = 'went_online'`, ws).Scan(&events); err != nil || events != 0 {
		t.Fatalf("older business through the other pages: %d events (%v), want none", events, err)
	}

	review := uploadKeyedPhoto(t, owner, photoFormKey(t, owner), 1)
	u, err := url.Parse(review)
	if err != nil || !strings.HasPrefix(review, handlers.GoOnlineReviewPath) {
		t.Fatalf("photo upload redirect %q (%v)", review, err)
	}
	owner.expect(http.MethodPost, handlers.GoOnlineReviewPath, url.Values{"id": {u.Query().Get("id")},
		"version": {formVersion(t, owner.page(review))}, "name": {"Honey cake"}}, handlers.GoOnlineLivePath, "", "")

	var timed int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM growth_conversion_events WHERE workspace_id = $1
		AND event_type = 'went_online' AND seconds_from_signin BETWEEN 0 AND 600`, ws).Scan(&timed); err != nil || timed != 1 {
		t.Fatalf("older business through Go online: %d timed events (%v), want 1", timed, err)
	}
	funnel, err := repository.OnboardingFunnelSince(ctx, pool, 30)
	if err != nil || funnel.WentOnline != 1 || funnel.Timed != 1 {
		t.Fatalf("growth figure %+v (%v), want 1 online, timed", funnel, err)
	}
	// The event is not when this shop first went online.
	list, _, err := success.Load(ctx, pool, time.Now())
	if err != nil || len(list) != 1 {
		t.Fatalf("customer success: %d businesses, %v", len(list), err)
	}
	if _, online, _ := list[0].Times(); online != "not recorded" {
		t.Errorf("older shop went online %q, want not recorded", online)
	}
}
