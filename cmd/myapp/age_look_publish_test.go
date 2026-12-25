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

// Sell all online leaves out an imported cigarette nobody marked and names
// it (#1594). On its own page the owner is asked once, and can still put
// an item online that anyone can buy.
func TestLookAlikesNeedTheOwnersAnswer(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_age_look")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "look-owner@example.test")
	products := repository.NewProductRepository(repository.New(pool))
	create := func(name string) int {
		t.Helper()
		p, err := products.Create(ctx, domain.Product{WorkspaceID: owner.Workspace.ID, Name: name, SKU: name, Price: 9, Status: "active"}, owner.User)
		if err != nil {
			t.Fatal(err)
		}
		return p.ID
	}
	online := func(id int) bool {
		t.Helper()
		o, err := repository.GetProductOnline(ctx, pool, owner.Workspace.ID, id)
		if err != nil {
			t.Fatal(err)
		}
		return o.Published
	}
	cigs, gum, lighter := create("Marlboro Red"), create("Spearmint gum"), create("Cigarette lighter case")

	accounts := repository.NewAccountRepository(repository.New(pool))
	token := strings.Repeat("k", 43)
	if err := accounts.CreateSession(ctx, owner.User.ID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	office := &browser{t: t, app: app, cookies: map[string]string{"aumkeeper_session": token}}
	const list = "/online-store/products"

	// The review offers only the gum as a choice.
	if page := office.page(list + "?show=waiting"); strings.Count(page, `name="pick"`) != 1 || !strings.Contains(page, "Looks like tobacco or vapor.") {
		t.Fatal("the review should point out the look-alikes and not offer them as a choice")
	}
	// A catalog with look-alikes is published in bulk only after the owner
	// says they looked through it (#1639).
	seen := seenOn(t, office.page(list+"?confirm=all"))
	rec := office.do(http.MethodPost, list, url.Values{"action": {"all"}, "confirm": {"yes"}, "seen": {seen}})
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || loc != list+"?confirm=all&tick=1#age-check" || online(gum) {
		t.Fatalf("sell all without the tick: %d %q, gum online=%t", rec.Code, loc, online(gum))
	}
	rec = office.do(http.MethodPost, list, url.Values{"action": {"all"}, "confirm": {"yes"}, "seen": {seen}, "checked": {"yes"}})
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || loc != list+"?added=1&left=1" {
		t.Fatalf("sell all: %d %q", rec.Code, loc)
	}
	if online(cigs) || online(lighter) || !online(gum) {
		t.Fatal("sell all should put only the gum online")
	}
	page := office.page(list + "?added=1&left=1")
	cigsPath := "/products/" + strconv.Itoa(cigs)
	if !strings.Contains(page, "2 products aren't online yet.") || !strings.Contains(page, `href="`+cigsPath+`#age">Marlboro Red</a>`) {
		t.Fatal("the page should say how many were left out and link to each")
	}

	// Saving one from the list sends the owner to the product's page.
	rec = office.do(http.MethodPost, list, url.Values{"id": {strconv.Itoa(cigs)}, "price": {"9"}, "published": {"on"}, "pickup": {"on"}})
	if loc := rec.Header().Get("Location"); rec.Code != http.StatusSeeOther || !strings.Contains(loc, "problem=check") || online(cigs) {
		t.Fatalf("list save of a look-alike: %d %q online=%t", rec.Code, loc, online(cigs))
	}

	// The product page asks once and keeps what was typed.
	path := "/products/" + strconv.Itoa(lighter)
	form := url.Values{"onlinePrice": {"7.25"}, "published": {"1"}, "pickup": {"1"}}
	rec = office.do(http.MethodPost, path+"/online", form)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `name="anyAge"`) || !strings.Contains(rec.Body.String(), `value="7.25"`) || online(lighter) {
		t.Fatalf("publish without an answer: status %d online=%t", rec.Code, online(lighter))
	}
	form.Set("anyAge", "1")
	if rec = office.do(http.MethodPost, path+"/online", form); rec.Code != http.StatusSeeOther || !online(lighter) {
		t.Fatalf("publish with an answer: status %d online=%t", rec.Code, online(lighter))
	}
	form.Del("anyAge")
	if rec = office.do(http.MethodPost, path+"/online", form); rec.Code != http.StatusSeeOther {
		t.Fatalf("saving it again asked again: status %d", rec.Code)
	}
	if strings.Contains(office.page(path), `name="anyAge"`) || strings.Contains(office.page("/products/"+strconv.Itoa(gum)), `name="anyAge"`) {
		t.Error("the question shows on a product that needs no answer")
	}

	// Once marked, the cigarettes are settled: nothing is left to list.
	if rec = office.do(http.MethodPost, cigsPath+"/age", url.Values{"minAge": {"21"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("set the age limit: status %d", rec.Code)
	}
	if page := office.page(list + "?left=1"); strings.Contains(page, `id="left-out"`) || strings.Contains(page, "Publish all eligible products") {
		t.Error("a product with an age limit is still offered for online sale")
	}
}
