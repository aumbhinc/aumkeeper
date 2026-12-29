package services

import (
	"bytes"
	"errors"
	"slices"
	"testing"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// A product turned into a dish made to order loses its stock limit, so one
// with no price would sell at 0 without end: the check names it and the
// owner confirms it (review of #1782, #1432).

func TestImportMenuFreeDishIsNamed(t *testing.T) {
	catalog := []domain.Product{{ID: 1, SKU: "SOUP", Name: "Soup", Status: domain.ProductStatusActive}}
	src := []byte("sku,name,made_to_order,price\nSOUP,Soup,yes,0\nTEA,Tea,yes,0\n")
	r := reviewMenu(t, src, catalog, nil, "price", "madetoorder")
	soup := rowNamed(t, r, "Soup")
	if soup.Outcome != ImportUpdate || soup.Change.MadeToOrder == nil || !soup.Change.FreeDish() || soup.Change.Priced == nil || *soup.Change.Priced != 0 {
		t.Fatalf("soup: %s %+v; want an update to a dish at 0", soup.Outcome, soup.Change)
	}
	if got := r.FreeDishes(); !slices.Equal(got, []string{"Soup"}) {
		t.Errorf("free dishes %q, want Soup", got)
	}
	// A new dish still needs its price, as before.
	if tea := rowNamed(t, r, "Tea"); tea.Outcome != ImportError {
		t.Errorf("tea: %s %q", tea.Outcome, tea.Reason)
	}
	// A blank price, or price not ticked: it sells at the 0 on record too.
	for _, x := range []struct {
		src     string
		updates []string
	}{
		{"sku,name,made_to_order,price\nSOUP,Soup,yes,\n", []string{"price", "madetoorder"}},
		{"sku,name,made_to_order,price\nSOUP,Soup,yes,6\n", []string{"madetoorder"}},
		{"sku,name\nSOUP,Soup\n", []string{"madetoorder"}},
	} {
		menu := menuYes()
		if r := reviewMenu(t, []byte(x.src), catalog, menu, x.updates...); !slices.Equal(r.FreeDishes(), []string{"Soup"}) {
			t.Errorf("%q ticked %v: free dishes %q", x.src, x.updates, r.FreeDishes())
		}
	}

	// With its price in the file, or one on record, it is no free dish.
	if r := reviewMenu(t, []byte("sku,name,made_to_order,price\nSOUP,Soup,yes,6\n"), catalog, nil, "price", "madetoorder"); len(r.FreeDishes()) != 0 || rowNamed(t, r, "Soup").Change.Price == nil {
		t.Errorf("priced in the file: %q %+v", r.FreeDishes(), rowNamed(t, r, "Soup").Change)
	}
	priced := []domain.Product{{ID: 1, SKU: "SOUP", Name: "Soup", Price: 4.5, Status: domain.ProductStatusActive}}
	p := reviewMenu(t, src, priced, nil, "price", "madetoorder")
	if c := rowNamed(t, p, "Soup").Change; len(p.FreeDishes()) != 0 || c == nil || c.Priced == nil || *c.Priced != 450 {
		t.Errorf("priced on record: %q %+v; want a dish at 4.50", p.FreeDishes(), c)
	}
	// The approval covers the price it will sell at: a page shown at 4.50
	// can't approve it at 0.
	if p.Digest() == r.Digest() {
		t.Error("the digest doesn't change with the price on record")
	}
	// A dish stocked again, or a stocked product, is no free dish.
	dish := []domain.Product{{ID: 1, SKU: "SOUP", Name: "Soup", MadeToOrder: true, Status: domain.ProductStatusActive}}
	if r := reviewMenu(t, []byte("sku,name,made_to_order\nSOUP,Soup,no\n"), dish, nil, "madetoorder"); len(r.FreeDishes()) != 0 {
		t.Errorf("stocked again: %q", r.FreeDishes())
	}
}

// Through the database: without the owner's tick nothing is done; with it,
// the product becomes a free dish, as intended. A price that changes after
// the start leaves the row alone.
func TestProductImportFreeDishNeedsTheOwnersTick(t *testing.T) {
	ctx, pool, ws, _ := importTestDB(t)
	repos := repository.New(pool)
	products := NewProductService(repository.NewProductRepository(repos))
	s := NewProductImports(repository.NewProductImportRepository(repos), products)
	by := domain.User{Email: "o@example.com"}
	state := func(id int) (track bool, price float64) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT track_stock, price FROM products WHERE id = $1`, id).Scan(&track, &price); err != nil {
			t.Fatal(err)
		}
		return
	}
	prepare := func(sku string, price float64) (domain.Product, domain.ProductImport, ImportReview) {
		t.Helper()
		p, err := products.CreateProductAs(ctx, domain.Product{WorkspaceID: ws, SKU: sku, Name: "Soup " + sku, Price: price, Status: domain.ProductStatusActive}, by)
		if err != nil {
			t.Fatal(err)
		}
		id, err := s.Upload(ctx, ws, by, "menu.csv", bytes.NewReader([]byte("sku,name,made_to_order,price\n"+sku+",Soup "+sku+",yes,0\n")))
		if err != nil {
			t.Fatal(err)
		}
		i := getImport(t, ctx, s, ws, id)
		if err := s.SetUpdates(ctx, i, map[string]bool{"madetoorder": true, "price": true}); err != nil {
			t.Fatal(err)
		}
		i = getImport(t, ctx, s, ws, id)
		review, err := s.Review(ctx, i)
		if err != nil {
			t.Fatal(err)
		}
		return p, i, review
	}

	soup, i, review := prepare("SOUP", 0)
	if !slices.Equal(review.FreeDishes(), []string{"Soup SOUP"}) {
		t.Fatalf("free dishes %q", review.FreeDishes())
	}
	if err := s.Start(ctx, i, i.Revision, review.Digest(), false); !errors.Is(err, ErrImportFreeDish) {
		t.Fatalf("start without the tick: %v", err)
	}
	if i = getImport(t, ctx, s, ws, i.ID); i.Status != domain.ImportDraft {
		t.Fatalf("started without the tick: %s", i.Status)
	}
	if err := s.Start(ctx, i, i.Revision, review.Digest(), true); err != nil {
		t.Fatal(err)
	}
	work(t, ctx, s)
	if i = getImport(t, ctx, s, ws, i.ID); i.Updated != 1 {
		t.Fatalf("with the tick: %+v", i)
	}
	if track, price := state(soup.ID); track || price != 0 {
		t.Errorf("soup: tracks stock %v at %v; want a free dish", track, price)
	}

	// The owner prices it on the product page, then undoes the import: the
	// import never changed the price, so the undo still puts stock tracking
	// back and leaves the owner's price as it is (review of #1783).
	if _, err := pool.Exec(ctx, `UPDATE products SET price = 6 WHERE id = $1`, soup.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Undo(ctx, ws, i.ID); err != nil {
		t.Fatal(err)
	}
	work(t, ctx, s)
	if i = getImport(t, ctx, s, ws, i.ID); i.Status != domain.ImportUndone || i.Restored != 1 {
		t.Fatalf("undo after a price edit: %s, %d restored; want undone, 1", i.Status, i.Restored)
	}
	if track, price := state(soup.ID); !track || price != 6 {
		t.Errorf("after the undo: tracks stock %v at %v; want true at the owner's 6", track, price)
	}

	// Shown at 4.50, approved, and the price is taken off before it runs:
	// the row is left alone, since nobody approved a dish at 0.
	broth, i, review := prepare("BROTH", 4.5)
	if len(review.FreeDishes()) != 0 {
		t.Fatalf("priced: free dishes %q", review.FreeDishes())
	}
	if err := s.Start(ctx, i, i.Revision, review.Digest(), false); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE products SET price = 0 WHERE id = $1`, broth.ID); err != nil {
		t.Fatal(err)
	}
	work(t, ctx, s)
	if i = getImport(t, ctx, s, ws, i.ID); i.Updated != 0 {
		t.Errorf("a dish at a price the owner wasn't shown: %+v", i)
	}
	if track, _ := state(broth.ID); !track {
		t.Error("broth became a dish at 0")
	}
}
