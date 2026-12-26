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

// The owner sets up a dish's questions on its page (#1555): a required side
// and priced extras. A refused question keeps what was typed, a choice
// keeps its identity when only its price changes, members can't change
// them, and nobody can change another business's.
func TestProductPageSetsDishChoices(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_dish_choices_owner")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "choices-owner@example.test")
	neighbor := newAccount(t, ctx, pool, "choices-neighbor@example.test")
	products := repository.NewProductRepository(repository.New(pool))
	create := func(a domain.Account, name string) int {
		t.Helper()
		p, err := products.Create(ctx, domain.Product{WorkspaceID: a.Workspace.ID, Name: name, SKU: strings.ToUpper(name), Price: 8, Status: "active"}, a.User)
		if err != nil {
			t.Fatal(err)
		}
		return p.ID
	}
	burger, theirs := create(owner, "Burger"), create(neighbor, "Pie")
	accounts := repository.NewAccountRepository(repository.New(pool))
	token := strings.Repeat("c", 43)
	if err := accounts.CreateSession(ctx, owner.User.ID, scheduleTokenHash(token), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	app := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)
	office := &browser{t: t, app: app, cookies: map[string]string{"aumkeeper_session": token}}
	path := "/products/" + strconv.Itoa(burger)

	if page := office.page(path); !strings.Contains(page, `id="choices"`) || !strings.Contains(page, "Add a question") {
		t.Fatal("the product page should offer choices")
	}
	// Refused, with what was typed kept.
	rec := office.do(http.MethodPost, path+"/choices", url.Values{"name": {"Extras"}, "kind": {"optional"}, "lines": {"Cheese +lots"}})
	if rec.Code != http.StatusUnprocessableEntity || strings.Count(rec.Body.String(), "Write an extra price after a plus sign") != 1 || !strings.Contains(rec.Body.String(), ">Cheese &#43;lots</textarea>") {
		t.Fatalf("a price that can't be read: status %d %s", rec.Code, rec.Body)
	}
	if rec := office.do(http.MethodPost, path+"/choices", url.Values{"name": {"Which side?"}, "kind": {"required"}, "lines": {"Fries\nfries"}}); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("a choice twice: status %d", rec.Code)
	}

	for _, form := range []url.Values{
		{"name": {"Which side?"}, "kind": {"required"}, "lines": {"Fries\r\nSalad +0.50\r\n"}},
		{"name": {"Extras"}, "kind": {"optional"}, "maxPicks": {"2"}, "lines": {"Cheese +0.75\nBacon +$1.50"}},
	} {
		if rec := office.do(http.MethodPost, path+"/choices", form); rec.Code != http.StatusSeeOther {
			t.Fatalf("save %s: status %d %s", form.Get("name"), rec.Code, rec.Body)
		}
	}
	groups, err := repository.ProductChoiceGroups(ctx, pool, owner.Workspace.ID, burger)
	if err != nil || len(groups) != 2 {
		t.Fatalf("groups: %+v (%v)", groups, err)
	}
	if g := groups[0]; !g.Required || g.Name != "Which side?" || len(g.Choices) != 2 || g.Choices[1].Name != "Salad" || g.Choices[1].PriceCents != 50 {
		t.Errorf("side: %+v", g)
	}
	if g := groups[1]; g.Required || g.MaxPicks != 2 || g.Choices[0].PriceCents != 75 || g.Choices[1].Name != "Bacon" || g.Choices[1].PriceCents != 150 {
		t.Errorf("extras: %+v", g)
	}
	page := office.page(path + "?msg=choices")
	for _, want := range []string{"Choices saved.", "Customers must choose one.", "Optional: customers may choose up to 2.", "Salad &#43;$0.50", "Choices added: Extras (up to 2: Cheese &#43;$0.75, Bacon &#43;$1.50)"} {
		if !strings.Contains(page, want) {
			t.Errorf("the product page lacks %q", want)
		}
	}

	// Cheese costs more: the same choice, a new price.
	cheese := groups[1].Choices[0].ID
	if rec := office.do(http.MethodPost, path+"/choices", url.Values{"group": {strconv.Itoa(groups[1].ID)}, "name": {"Extras"}, "kind": {"optional"}, "maxPicks": {"2"}, "lines": {"Cheese +1.00\nBacon +1.50"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("change cheese: status %d", rec.Code)
	}
	groups, _ = repository.ProductChoiceGroups(ctx, pool, owner.Workspace.ID, burger)
	if c := groups[1].Choices[0]; c.ID != cheese || c.PriceCents != 100 {
		t.Errorf("cheese after the change: %+v (was id %d)", c, cheese)
	}

	// A member can't change them; another business's product and question
	// are not found.
	clerk := addMember(t, ctx, pool, accounts, app, owner.Workspace.ID, "choices-clerk@example.test", domain.RoleMember, "m")
	if rec := clerk.do(http.MethodPost, path+"/choices", url.Values{"name": {"Free"}, "kind": {"optional"}, "lines": {"Gold"}}); rec.Code != http.StatusForbidden {
		t.Errorf("member: status %d", rec.Code)
	}
	if rec := office.do(http.MethodPost, "/products/"+strconv.Itoa(theirs)+"/choices", url.Values{"name": {"Free"}, "kind": {"optional"}, "lines": {"Gold"}}); rec.Code != http.StatusNotFound {
		t.Errorf("another business's product: status %d", rec.Code)
	}
	if g, _ := repository.ProductChoiceGroups(ctx, pool, neighbor.Workspace.ID, theirs); len(g) != 0 {
		t.Errorf("the neighbor's product got %d questions", len(g))
	}

	// Removing a question.
	if rec := office.do(http.MethodPost, path+"/choices/"+strconv.Itoa(groups[0].ID)+"/delete", nil); rec.Code != http.StatusSeeOther {
		t.Fatalf("remove: status %d", rec.Code)
	}
	if rec := office.do(http.MethodPost, "/products/"+strconv.Itoa(theirs)+"/choices/"+strconv.Itoa(groups[1].ID)+"/delete", nil); rec.Code != http.StatusNotFound {
		t.Errorf("removing through another business's product: status %d", rec.Code)
	}
	if g, _ := repository.ProductChoiceGroups(ctx, pool, owner.Workspace.ID, burger); len(g) != 1 || g[0].Name != "Extras" {
		t.Errorf("after removing the side: %+v", g)
	}
	if !strings.Contains(office.page(path), "Choices removed: Which side?") {
		t.Error("the history lacks the removal")
	}
}
