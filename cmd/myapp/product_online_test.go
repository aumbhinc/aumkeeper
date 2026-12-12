package main

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// An owner publishes a product from its own page, and only their own.
func TestProductPagePublishesOnline(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_product_online")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "online-owner@example.test")
	neighbor := newAccount(t, ctx, pool, "online-neighbor@example.test")
	products := repository.NewProductRepository(repository.New(pool))
	create := func(a domain.Account, name string) int {
		t.Helper()
		p, err := products.Create(ctx, domain.Product{WorkspaceID: a.Workspace.ID, Name: name, SKU: name, Price: 5, Status: "active"}, a.User)
		if err != nil {
			t.Fatal(err)
		}
		return p.ID
	}
	apples, theirs := create(owner, "Apples"), create(neighbor, "Pears")
	if err := repository.SaveStorefront(ctx, pool, owner.Workspace.ID, repository.Storefront{
		WorkspaceID: owner.Workspace.ID, Slug: "apple-shop", DisplayName: "Apple Shop", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	token := strings.Repeat("o", 43)
	if err := repository.NewAccountRepository(repository.New(pool)).CreateSession(ctx, owner.User.ID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	office := &browser{t: t, app: app, cookies: map[string]string{"aumkeeper_session": token}}

	path := "/products/" + strconv.Itoa(apples)
	for _, want := range []string{`id="online"`, `value="5.00"`, "Show in online store"} {
		if !strings.Contains(office.page(path), want) {
			t.Fatalf("product page should show %q", want)
		}
	}

	rec := office.do(http.MethodPost, path+"/online", url.Values{"onlinePrice": {"6.99"}, "published": {"1"}, "pickup": {"1"}})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("publish: status %d", rec.Code)
	}
	got, err := repository.GetProductOnline(ctx, pool, owner.Workspace.ID, apples)
	if err != nil || !got.Published || !got.Pickup || got.PriceCents != 699 {
		t.Fatalf("saved %+v (%v)", got, err)
	}

	for name, form := range map[string]url.Values{
		"no fulfillment": {"onlinePrice": {"6.99"}, "published": {"1"}},
		"no price":       {"onlinePrice": {""}, "published": {"1"}, "pickup": {"1"}},
		"not a number":   {"onlinePrice": {"cheap"}, "published": {"1"}, "pickup": {"1"}},
	} {
		if rec := office.do(http.MethodPost, path+"/online", form); rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("%s: status %d", name, rec.Code)
		}
	}

	rec = office.do(http.MethodPost, "/products/"+strconv.Itoa(theirs)+"/online", url.Values{"onlinePrice": {"1"}, "published": {"1"}, "pickup": {"1"}})
	if rec.Code != http.StatusNotFound {
		t.Fatalf("another workspace's product: status %d", rec.Code)
	}
	if got, err := repository.GetProductOnline(ctx, pool, neighbor.Workspace.ID, theirs); err != nil || got.Published {
		t.Fatalf("neighbor's product changed: %+v (%v)", got, err)
	}
}
