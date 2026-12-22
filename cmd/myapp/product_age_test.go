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

// An owner marks a product 21 and over from its page (#1166): it comes off
// the online store, the change is in its history, the products list shows
// a 21+ badge, and it can't be put online again until the limit is removed.
// Members can't change it, and nobody can change another business's.
func TestProductPageSetsAgeLimit(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_product_age")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "age-owner@example.test")
	neighbor := newAccount(t, ctx, pool, "age-neighbor@example.test")
	products := repository.NewProductRepository(repository.New(pool))
	create := func(a domain.Account, name string) int {
		t.Helper()
		p, err := products.Create(ctx, domain.Product{WorkspaceID: a.Workspace.ID, Name: name, SKU: name, Price: 9, Status: "active"}, a.User)
		if err != nil {
			t.Fatal(err)
		}
		return p.ID
	}
	vape, theirs := create(owner, "Vape"), create(neighbor, "Cigar")
	if err := repository.SaveStorefront(ctx, pool, owner.Workspace.ID, repository.Storefront{
		WorkspaceID: owner.Workspace.ID, Slug: "age-shop", DisplayName: "Age Shop", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := repository.SaveOnlinePublishing(ctx, pool, owner.Workspace.ID, vape,
		repository.OnlinePublishing{Published: true, Pickup: true, PriceCents: 900}); err != nil {
		t.Fatal(err)
	}

	accounts := repository.NewAccountRepository(repository.New(pool))
	token := strings.Repeat("a", 43)
	if err := accounts.CreateSession(ctx, owner.User.ID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	office := &browser{t: t, app: app, cookies: map[string]string{"aumkeeper_session": token}}
	path := "/products/" + strconv.Itoa(vape)

	if page := office.page(path); !strings.Contains(page, `id="age"`) || !strings.Contains(page, "21 and over") {
		t.Fatal("product page should offer the age limit")
	}

	// A minimum age that isn't offered is refused.
	if rec := office.do(http.MethodPost, path+"/age", url.Values{"minAge": {"19"}}); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("19: status %d", rec.Code)
	}

	// 21 and over: off the online store, in the history.
	if rec := office.do(http.MethodPost, path+"/age", url.Values{"minAge": {"21"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("set 21: status %d", rec.Code)
	}
	if age, err := repository.ProductMinAge(ctx, pool, owner.Workspace.ID, vape); err != nil || age == nil || *age != 21 {
		t.Fatalf("min age = %v (%v)", age, err)
	}
	if o, err := repository.GetProductOnline(ctx, pool, owner.Workspace.ID, vape); err != nil || o.Published {
		t.Fatalf("still online after the age limit: %+v (%v)", o, err)
	}
	page := office.page(path)
	for _, want := range []string{"Age restriction set to 21 and over (sold in store only)", `<option value="21" selected>`, "can't be shown online"} {
		if !strings.Contains(page, want) {
			t.Errorf("product page lacks %q", want)
		}
	}
	if list := office.page("/products"); !strings.Contains(list, `class="age-badge"`) || !strings.Contains(list, ">21+</span>") {
		t.Error("products list should show the 21+ badge")
	}

	// It can't be put online while restricted.
	rec := office.do(http.MethodPost, path+"/online", url.Values{"onlinePrice": {"9"}, "published": {"1"}, "pickup": {"1"}})
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "sold in your store only") {
		t.Fatalf("publish restricted: status %d", rec.Code)
	}

	// A member can't change it; another business's product is not found.
	clerk := addMember(t, ctx, pool, accounts, app, owner.Workspace.ID, "age-clerk@example.test", domain.RoleMember, "c")
	if rec := clerk.do(http.MethodPost, path+"/age", url.Values{"minAge": {""}}); rec.Code != http.StatusForbidden {
		t.Fatalf("member: status %d location %q", rec.Code, rec.Header().Get("Location"))
	}
	if rec := office.do(http.MethodPost, "/products/"+strconv.Itoa(theirs)+"/age", url.Values{"minAge": {"21"}}); rec.Code != http.StatusNotFound {
		t.Fatalf("another business: status %d", rec.Code)
	}
	if age, err := repository.ProductMinAge(ctx, pool, neighbor.Workspace.ID, theirs); err != nil || age != nil {
		t.Fatalf("neighbor's product changed: %v (%v)", age, err)
	}

	// Removing the limit is recorded and does not put it back online.
	if rec := office.do(http.MethodPost, path+"/age", url.Values{"minAge": {""}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("clear: status %d", rec.Code)
	}
	if age, _ := repository.ProductMinAge(ctx, pool, owner.Workspace.ID, vape); age != nil {
		t.Fatalf("still restricted: %v", *age)
	}
	if o, _ := repository.GetProductOnline(ctx, pool, owner.Workspace.ID, vape); o.Published {
		t.Fatal("clearing the limit put the product back online")
	}
	if !strings.Contains(office.page(path), "Age restriction removed") {
		t.Error("history lacks the removal")
	}
}
