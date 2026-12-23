package services

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"aumkeeper/internal/aispend"
	"aumkeeper/internal/assistant"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/menufetch"
	"aumkeeper/internal/repository"

	"github.com/jackc/pgx/v5/pgxpool"
)

// scriptedMenu answers as the model would, through the real checks.
type scriptedMenu struct {
	raw  string
	err  error
	wait chan struct{}
	got  domain.MenuSource
}

func (m *scriptedMenu) ReadMenu(ctx context.Context, src domain.MenuSource) (domain.MenuDraft, error) {
	m.got = src
	if m.wait != nil {
		<-m.wait
	}
	if m.err != nil {
		return domain.MenuDraft{}, m.err
	}
	return assistant.CheckMenu([]byte(m.raw), src)
}

// What a model could answer for testdata/import/brand_menu.html, with a price, a size
// and a dish that aren't on it.
const brandAnswer = `{"currency":"","items":[
	{"name":"Hand-Breaded Chicken","category":"Chicken","price":"","description":"","variants":[]},
	{"name":"Hand-Breaded Chicken Meals","category":"Chicken","price":"","description":"","variants":[{"name":"2 pc","price":""},{"name":"3 pc","price":""},{"name":"4 pc","price":""},{"name":"12 pc","price":""}]},
	{"name":"Fries","category":"Sides","price":"2.49","description":"","variants":[]},
	{"name":"Mashed Potatoes & Gravy","category":"Sides","price":"","description":"","variants":[]},
	{"name":"Honey Biscuits","category":"Sides","price":"","description":"Warm biscuits with a honey glaze.","variants":[]},
	{"name":"Free lobster","category":"","price":"1.00","description":"","variants":[]}]}`

var menuPool *pgxpool.Pool // of the running test

func menuTest(t *testing.T, m *scriptedMenu) (context.Context, *ProductImports, *ProductService, domain.Workspace, domain.Workspace) {
	t.Helper()
	ctx, pool, ws, other := importTestDB(t)
	menuPool = pool
	repos := repository.New(pool)
	products := NewProductService(repository.NewProductRepository(repos))
	s := NewProductImports(repository.NewProductImportRepository(repos), products).WithMenus(m)
	page, err := os.ReadFile("testdata/import/brand_menu.html")
	if err != nil {
		t.Fatal(err)
	}
	s.menus.fetch = func(context.Context, string) ([]byte, error) { return page, nil }
	return ctx, s, products, domain.Workspace{ID: ws, Currency: "USD"}, domain.Workspace{ID: other, Currency: "NPR"}
}

func readMenu(t *testing.T, ctx context.Context, s *ProductImports, ws domain.Workspace, up MenuUpload) domain.ProductImport {
	t.Helper()
	id, err := s.ReadMenu(ctx, ws, domain.User{Email: "o@example.com"}, up)
	if err != nil {
		t.Fatal(err)
	}
	s.menus.running.Wait()
	return getImport(t, ctx, s, ws.ID, id)
}

// A convenience store that also sells a brand's food: the menu joins the
// shelf products, unpriced dishes stay drafts, and nothing is made up.
func TestMenuFromAWebPage(t *testing.T) {
	ctx, s, products, ws, other := menuTest(t, &scriptedMenu{raw: brandAnswer})
	startImport(t, ctx, s, ws.ID, "Name,UPC,Price,Stock\nCola 20 oz,012000001291,2.29,48\nFries,,1.99,3\n")
	work(t, ctx, s)

	i := readMenu(t, ctx, s, ws, MenuUpload{Address: "example.com/menu?session=secret"})
	if i.Status != domain.ImportDraft || i.FileName != "example.com/menu" || !strings.Contains(i.Note, "2 items or sizes") || !strings.Contains(i.Note, "1 price") {
		t.Fatalf("%s %q %q", i.Status, i.FileName, i.Note)
	}
	review, err := s.Review(ctx, i)
	if err != nil {
		t.Fatal(err)
	}
	// Three meal sizes, chicken, potatoes and biscuits; the shop's own Fries stay as they are.
	if review.Create != 6 || review.Skip != 1 || review.Errors != 0 || len(review.Menu) != 7 || len(review.Notes) != 0 {
		t.Fatalf("create %d skip %d errors %d lines %d notes %q", review.Create, review.Skip, review.Errors, len(review.Menu), review.Notes)
	}
	for _, l := range review.Menu {
		if l.Price != "" || l.Description != "" {
			t.Errorf("%s: price %q, description %q", l.Name, l.Price, l.Description)
		}
	}

	// The owner prices one meal, renames it, and takes the biscuits off.
	edits := map[int]MenuEdit{1: {Keep: true, Name: "Chicken Meal", Price: "$8.99"}, 6: {}}
	if _, err := s.EditMenu(ctx, domain.ProductImport{ID: i.ID, WorkspaceID: other.ID, Kind: i.Kind, Status: i.Status, Revision: 1, File: i.File}, 1, edits); !errors.Is(err, repository.ErrImportChanged) {
		t.Errorf("another business edited it: %v", err)
	}
	next, err := s.EditMenu(ctx, i, 1, edits)
	if err != nil || next != 2 {
		t.Fatalf("revision %d %v", next, err)
	}
	if _, err := s.EditMenu(ctx, i, 1, edits); !errors.Is(err, repository.ErrImportChanged) {
		t.Errorf("an older page edited it: %v", err)
	}
	if err := s.Start(ctx, ws.ID, i.ID, 1); !errors.Is(err, repository.ErrImportChanged) {
		t.Errorf("an older page approved it: %v", err)
	}
	if err := s.Start(ctx, ws.ID, i.ID, 2); err != nil {
		t.Fatal(err)
	}
	work(t, ctx, s)
	if i = getImport(t, ctx, s, ws.ID, i.ID); i.Status != domain.ImportDone || i.Created != 5 || i.Skipped != 1 {
		t.Fatalf("%+v", i)
	}
	list, err := products.ListProducts(ctx, ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	drafts := 0
	for _, p := range list {
		switch {
		case p.Name == "Cola 20 oz" || p.Name == "Fries":
			if p.Status != domain.ProductStatusActive {
				t.Errorf("%s is %s", p.Name, p.Status)
			}
			continue
		case strings.Contains(p.Name, "Chicken Meal") && p.Family == "Chicken Meal":
			if p.Variant != "2 pc" || p.Price != 8.99 || p.Category != "Chicken" {
				t.Errorf("the meal: %+v", p)
			}
		}
		drafts++
		if p.Status != domain.ProductStatusDraft || p.StockQuantity != 0 || p.OnReorderList() || p.Attributes["Source"] != "Menu" {
			t.Errorf("%s: %s, stock %d, %v", p.Name, p.Status, p.StockQuantity, p.Attributes)
		}
	}
	if drafts != 5 {
		t.Errorf("%d drafts", drafts)
	}

	// Reading it again adds nothing twice; the renamed meal and the
	// biscuits are new to the catalog.
	again := readMenu(t, ctx, s, ws, MenuUpload{Address: "https://example.com/menu", WordingAllowed: true})
	review, err = s.Review(ctx, again)
	if err != nil || review.Create != 2 || review.Skip != 5 {
		t.Fatalf("again: create %d skip %d %v", review.Create, review.Skip, err)
	}
	if last := review.Menu[6]; last.Description != "Warm biscuits with a honey glaze." {
		t.Errorf("allowed wording: %+v", last)
	}
	// Undo takes out only the untouched drafts.
	if err := s.Undo(ctx, ws.ID, i.ID); err != nil {
		t.Fatal(err)
	}
	work(t, ctx, s)
	if list, _ = products.ListProducts(ctx, ws.ID); len(list) != 2 {
		t.Errorf("%d products left after undo", len(list))
	}
}

func TestMenuFilesAndCurrency(t *testing.T) {
	m := &scriptedMenu{raw: `{"currency":"$","items":[{"name":"Tea","category":"","price":"2.50","description":"","variants":[]}]}`}
	ctx, s, _, ws, other := menuTest(t, m)
	price := func(ws domain.Workspace) (string, string) {
		t.Helper()
		i := readMenu(t, ctx, s, ws, MenuUpload{FileName: "menu.pdf", Files: [][]byte{[]byte("%PDF-1.4 x")}})
		review, err := s.Review(ctx, i)
		if err != nil {
			t.Fatal(err)
		}
		return review.Menu[0].Price, i.Note
	}
	if p, note := price(ws); p != "2.50" || !strings.Contains(note, "compare every name") || len(m.got.PDF) == 0 {
		t.Errorf("%q %q", p, note)
	}
	// Never converted, never taken for rupees.
	if p, note := price(other); p != "" || !strings.Contains(note, "business uses NPR") {
		t.Errorf("dollars in a rupee business: %q %q", p, note)
	}
	for name, up := range map[string]MenuUpload{
		"nothing": {}, "a bad address": {Address: "ftp://x"}, "a text file": {Files: [][]byte{[]byte("hello")}},
		"two PDFs": {Files: [][]byte{[]byte("%PDF"), []byte("%PDF")}}, "five files": {Files: make([][]byte, 5)},
	} {
		if _, err := s.ReadMenu(ctx, ws, domain.User{}, up); !errors.Is(err, ErrImportFile) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestSameCurrency(t *testing.T) {
	for _, c := range []struct {
		mark, code string
		want       bool
	}{{"$", "USD", true}, {"US$", "USD", true}, {"usd", "USD", true}, {"", "NPR", true}, {"Rs.", "NPR", true}, {"NPR", "NPR", true}, {"$", "NPR", false}, {"€", "USD", false}, {"Rs", "USD", false}} {
		if got := sameCurrency(c.mark, c.code); got != c.want {
			t.Errorf("%q in %s: %v", c.mark, c.code, got)
		}
	}
}

// Every failure ends in words the owner can act on, and adds nothing.
func TestMenuThatCantBeRead(t *testing.T) {
	m := &scriptedMenu{raw: brandAnswer}
	ctx, s, products, ws, _ := menuTest(t, m)
	page := s.menus.fetch
	for _, c := range []struct {
		name  string
		fetch func(context.Context, string) ([]byte, error)
		err   error
		want  string
	}{
		{"site refuses", func(context.Context, string) ([]byte, error) { return nil, &menufetch.Error{Message: "It said no."} }, nil, "It said no."},
		{"script-only page", func(context.Context, string) ([]byte, error) {
			return []byte("<html><body><div id=app></div></body></html>"), nil
		}, nil, "PDF or photo"},
		{"no items", page, assistant.ErrUnreadable, "couldn't find any menu items"},
		{"too long", page, assistant.ErrMenuTooLong, "one page or section"},
		{"spending limit", page, &aispend.LimitError{Message: "Allowance used."}, "Allowance used."},
		{"slow", page, context.DeadlineExceeded, "took too long"},
		{"our fault", page, errors.New("secret detail"), "didn't work this time"},
	} {
		s.menus.fetch, m.err = c.fetch, c.err
		i := readMenu(t, ctx, s, ws, MenuUpload{Address: "example.com"})
		if i.Status != domain.ImportUnread || !strings.Contains(i.Note, c.want) || strings.Contains(i.Note, "secret") {
			t.Errorf("%s: %s %q", c.name, i.Status, i.Note)
		}
		if err := s.Start(ctx, ws.ID, i.ID, 1); !errors.Is(err, repository.ErrImportChanged) {
			t.Errorf("%s: started: %v", c.name, err)
		}
	}
	if list, _ := products.ListProducts(ctx, ws.ID); len(list) != 0 {
		t.Errorf("%d products added", len(list))
	}

	// One at a time, and a reading whose machine stopped doesn't block.
	s.menus.fetch, m.err, m.wait = page, nil, make(chan struct{})
	id, err := s.ReadMenu(ctx, ws, domain.User{}, MenuUpload{Address: "example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReadMenu(ctx, ws, domain.User{}, MenuUpload{Address: "example.com"}); !errors.Is(err, repository.ErrImportBusy) {
		t.Errorf("a second tap: %v", err)
	}
	if _, err := menuPool.Exec(ctx, `UPDATE product_imports SET created_at = NOW() - interval '4 minutes' WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
	if i := getImport(t, ctx, s, ws.ID, id); i.Status != domain.ImportUnread || !strings.Contains(i.Note, "stopped partway") {
		t.Errorf("stale: %s %q", i.Status, i.Note)
	}
	close(m.wait)
	s.menus.running.Wait()
	if i := getImport(t, ctx, s, ws.ID, id); i.Status != domain.ImportUnread {
		t.Errorf("a late answer revived it: %s", i.Status)
	}
}
