package repository

import (
	"bytes"
	"context"
	"os"
	"strconv"
	"testing"
	"time"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Branding persistence (#894, verifies #520): logo, banner, theme (colors
// and typography) and pickup details stay as the owner set them across
// Store Studio edits, unrelated settings saves, and a restart. Images live
// in Postgres (bytea), not on local disk, so a redeploy cannot lose them;
// the restart is modeled by closing the pool and reading through a new one.
func TestStorefrontBrandingSurvivesEditsAndRestart(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	closed := false
	defer func() {
		if !closed {
			pool.Close()
		}
	}()
	suffix := strconv.FormatInt(time.Now().UnixNano(), 36)
	email := "brand-persist-" + suffix + "@example.test"
	ws := newWorkspace(t, ctx, pool, email)
	var owner domain.User
	if err := pool.QueryRow(ctx, `SELECT id, email FROM users WHERE email = $1`, email).Scan(&owner.ID, &owner.Email); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET sales_tax_rate = 0 WHERE id = $1`, ws.ID); err != nil {
		t.Fatal(err)
	}
	slug := "brand-persist-" + suffix
	store := Storefront{WorkspaceID: ws.ID, Slug: slug, DisplayName: "Brand Persist", Description: "Fresh daily",
		ContactEmail: "hello-" + suffix + "@example.test", PickupAddress: "1 Main St", PublicPhone: "555-0101",
		ArrivalInstructions: "Ring the bell", Enabled: true}
	if err := SaveStorefront(ctx, pool, ws.ID, store); err != nil {
		t.Fatal(err)
	}

	logo := domain.ProductImage{ContentType: "image/png", Data: append([]byte("\x89PNG logo "), bytes.Repeat([]byte{1, 2, 3}, 50)...)}
	banner := domain.ProductImage{ContentType: "image/webp", Data: append([]byte("RIFF banner "), bytes.Repeat([]byte{4, 5, 6}, 80)...)}
	if err := SaveStorefrontBrand(ctx, pool, ws.ID, "logo", logo); err != nil {
		t.Fatal(err)
	}
	if err := SaveStorefrontBrand(ctx, pool, ws.ID, "banner", banner); err != nil {
		t.Fatal(err)
	}
	want := domain.StoreTheme{Accent: "forest", Type: "large",
		Hero: domain.StoreHero{Headline: "Tamales every morning"}, Sections: domain.SectionOrder("hero", "products", "pickup")}
	d, err := SaveStudioDraft(ctx, pool, ws.ID, owner, want, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := PublishStudioDraft(ctx, pool, ws.ID, owner, d.Revision); err != nil {
		t.Fatal(err)
	}

	// An order placed now keeps the pickup details it was given.
	var tea int
	if err := pool.QueryRow(ctx, `INSERT INTO products (workspace_id, sku, name, price, stock_quantity, status, online_published, online_pickup, online_price)
		VALUES ($1, 'TEA', 'Tea', 4, 50, 'active', true, true, 4) RETURNING id`, ws.ID).Scan(&tea); err != nil {
		t.Fatal(err)
	}
	order, err := CreateGuestPickup(ctx, pool, GuestPickup{
		WorkspaceID: ws.ID, Slug: slug, Name: "Ana Lee", Email: "ana-" + suffix + "@example.test", Phone: "555-0100",
		Token: "brand-persist-order-token-" + suffix, ExpectedCents: 400, UnitPrices: []int64{400},
		Items: []domain.OrderItem{{ProductID: tea, Quantity: 1}}, Now: time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	orderPickup := func(p *pgxpool.Pool) string {
		t.Helper()
		var s string
		if err := p.QueryRow(ctx, `SELECT pickup_details::text FROM pickup_workflows WHERE order_id = $1`, order.ID).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	orderBefore := orderPickup(pool)

	// check asserts the whole brand: name, description, contact, pickup,
	// logo and banner bytes and types (as customers fetch them), and the
	// published colors and typography.
	check := func(p *pgxpool.Pool, when string, wantStore Storefront) {
		t.Helper()
		got, err := PublicStorefront(ctx, p, wantStore.Slug)
		if err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		if !got.HasLogo || !got.HasBanner {
			t.Fatalf("%s: logo=%v banner=%v", when, got.HasLogo, got.HasBanner)
		}
		got.HasLogo, got.HasBanner = false, false
		wantCmp := wantStore
		wantCmp.PrepMinutes, wantCmp.CutoffMinutes = got.PrepMinutes, got.CutoffMinutes
		wantCmp.TimeZone, wantCmp.Theme = got.TimeZone, got.Theme
		wantCmp.Currency, wantCmp.Tax = "USD", currency.TaxFor("US", "", "")
		if got != wantCmp {
			t.Fatalf("%s: store details changed:\n got %+v\nwant %+v", when, got, wantCmp)
		}
		if !got.Theme.Equal(want) {
			t.Fatalf("%s: theme changed: %+v", when, got.Theme)
		}
		for kind, img := range map[string]domain.ProductImage{"logo": logo, "banner": banner} {
			data, ct, err := PublicStorefrontBrand(ctx, p, wantStore.Slug, kind)
			if err != nil || ct != img.ContentType || !bytes.Equal(data, img.Data) {
				t.Fatalf("%s: %s changed: type %q, %d bytes, %v", when, kind, ct, len(data), err)
			}
		}
	}
	check(pool, "after publish", store)

	// 1. Unrelated settings saves: owner details, pickup schedule, going
	// private and live again, and a settings save that repeats the name.
	store.Description = "Fresh daily, since 2020"
	store.PublicPhone = "555-0102"
	store.ArrivalInstructions = "Side door"
	if err := SaveStorefrontDetails(ctx, pool, ws.ID, store); err != nil {
		t.Fatal(err)
	}
	if err := SavePickupSchedule(ctx, pool, ws.ID, []domain.PickupInterval{{Weekday: time.Monday, Opens: 540, Closes: 1020}}, 15, 30); err != nil {
		t.Fatal(err)
	}
	if err := SetStorefrontLive(ctx, pool, ws.ID, false); err != nil {
		t.Fatal(err)
	}
	if err := SetStorefrontLive(ctx, pool, ws.ID, true); err != nil {
		t.Fatal(err)
	}
	store.Enabled = true
	check(pool, "after settings saves", store)
	if got := orderPickup(pool); got != orderBefore {
		t.Fatalf("settings edit changed an existing order's pickup details:\n was %s\n now %s", orderBefore, got)
	}

	// 2. Store Studio edits: saving a draft, discarding it, and replacing
	// then removing one image must not touch the other image or the
	// published look.
	if _, err := SaveStudioDraft(ctx, pool, ws.ID, owner, domain.StoreTheme{Accent: "plum", Type: "compact"}, 0); err != nil {
		t.Fatal(err)
	}
	check(pool, "with an unpublished draft", store)
	if err := DiscardStudioDraft(ctx, pool, ws.ID); err != nil {
		t.Fatal(err)
	}
	check(pool, "after discarding the draft", store)
	logo2 := domain.ProductImage{ContentType: "image/jpeg", Data: []byte("\xff\xd8 second logo")}
	if err := SaveStorefrontBrand(ctx, pool, ws.ID, "logo", logo2); err != nil {
		t.Fatal(err)
	}
	if data, ct, err := PublicStorefrontBrand(ctx, pool, slug, "logo"); err != nil || ct != logo2.ContentType || !bytes.Equal(data, logo2.Data) {
		t.Fatalf("replaced logo not served: %q %v", ct, err)
	}
	if data, _, err := PublicStorefrontBrand(ctx, pool, slug, "banner"); err != nil || !bytes.Equal(data, banner.Data) {
		t.Fatalf("replacing the logo changed the banner: %v", err)
	}
	if err := SaveStorefrontBrand(ctx, pool, ws.ID, "logo", logo); err != nil {
		t.Fatal(err)
	}
	if err := RemoveStorefrontBrand(ctx, pool, ws.ID, "banner"); err != nil {
		t.Fatal(err)
	}
	if s, err := PublicStorefront(ctx, pool, slug); err != nil || !s.HasLogo || s.HasBanner {
		t.Fatalf("removing the banner affected the logo: %+v %v", s, err)
	}
	if err := SaveStorefrontBrand(ctx, pool, ws.ID, "banner", banner); err != nil {
		t.Fatal(err)
	}
	check(pool, "after image edits", store)

	// 3. Restart / redeploy: every connection is dropped and a new pool
	// reads everything back from the database alone.
	pool.Close()
	closed = true
	pool2, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer pool2.Close()
	check(pool2, "after restart", store)
	if got := orderPickup(pool2); got != orderBefore {
		t.Fatalf("restart changed an order's pickup details: %s", got)
	}
}
