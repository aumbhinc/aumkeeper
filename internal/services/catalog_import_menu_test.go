package services

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// A menu as an Excel or CSV file (#1432).

// menuBook is an .xlsx with one sheet of rows, each cell a text or, when it
// reads as a number, a number.
func menuBook(t *testing.T, rows ...[]string) []byte {
	t.Helper()
	var sheet strings.Builder
	sheet.WriteString(`<worksheet><sheetData>`)
	for r, row := range rows {
		fmt.Fprintf(&sheet, `<row r="%d">`, r+1)
		for c, v := range row {
			ref := fmt.Sprintf("%c%d", 'A'+c, r+1)
			if _, err := fmt.Sscanf(v, "%g", new(float64)); err == nil && r > 0 {
				fmt.Fprintf(&sheet, `<c r="%s"><v>%s</v></c>`, ref, v)
			} else {
				fmt.Fprintf(&sheet, `<c r="%s" t="inlineStr"><is><t>%s</t></is></c>`, ref, v)
			}
		}
		sheet.WriteString(`</row>`)
	}
	sheet.WriteString(`</sheetData></worksheet>`)
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	w, err := z.Create("xl/worksheets/sheet1.xml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(sheet.String())); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// reviewMenu checks src against catalog as the page would, with the owner's
// answer about a menu and the details ticked to update.
func reviewMenu(t *testing.T, src []byte, catalog []domain.Product, menu *bool, updates ...string) ImportReview {
	t.Helper()
	ctx := context.Background()
	file, err := readUploaded(ctx, bytes.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	m := ImportMapping{Menu: menu}
	for _, f := range updates {
		if m.Update == nil {
			m.Update = map[string]bool{}
		}
		m.Update[f] = true
	}
	mapping, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	s := NewProductImports(nil, NewProductService(fixedCatalog{products: catalog}))
	r, err := s.Review(ctx, domain.ProductImport{WorkspaceID: 1, File: file, Mapping: mapping})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func menuYes() *bool { v := true; return &v }
func menuNo() *bool  { v := false; return &v }

func rowNamed(t *testing.T, r ImportReview, name string) ImportRow {
	t.Helper()
	for _, x := range r.Rows {
		if x.Name == name {
			return x
		}
	}
	t.Fatalf("no row %q in %+v", name, r.Rows)
	return ImportRow{}
}

const menuCSV = "name,price,cost,opening stock,category\n" +
	"Chicken curry plate,13.50,4.10,30,Mains\n" +
	"Garlic naan,3.00,0.60,40,Sides\n" +
	"Mango lassi 16 oz,4.50,1.20,,Drinks\n"

func TestImportMenuAnswerForTheWholeFile(t *testing.T) {
	book := menuBook(t,
		[]string{"Dish", "Price", "Cost", "Stock", "Menu section"},
		[]string{"Chicken curry plate", "13.5", "4.1", "30", "Mains"},
		[]string{"Garlic naan", "3", "0.6", "40", "Sides"},
		[]string{"Mango lassi 16 oz", "4.5", "1.2", "", "Drinks"},
	)
	for name, src := range map[string][]byte{"CSV": []byte(menuCSV), "Excel": book} {
		t.Run(name, func(t *testing.T) {
			// Without the answer, as before: stocked products with their stock.
			for _, menu := range []*bool{nil, menuNo()} {
				r := reviewMenu(t, src, nil, menu)
				if r.Create != 3 || r.Units != 70 {
					t.Fatalf("answer %v: %d to add, %d units; want 3 and 70", menu, r.Create, r.Units)
				}
				for _, x := range r.Rows {
					if x.Product().MadeToOrder {
						t.Errorf("answer %v: %s is made to order", menu, x.Name)
					}
				}
				if curry := rowNamed(t, r, "Chicken curry plate").Product(); curry.StockQuantity != 30 || curry.Price != 13.5 {
					t.Errorf("answer %v: curry %+v", menu, curry)
				}
			}
			// Yes: dishes that keep no stock, at the file's prices.
			r := reviewMenu(t, src, nil, menuYes())
			if r.Create != 3 || r.Units != 0 || r.Value != 0 {
				t.Fatalf("menu: %d to add, %d units worth %v; want 3, 0, 0", r.Create, r.Units, r.Value)
			}
			for name, price := range map[string]float64{"Chicken curry plate": 13.5, "Garlic naan": 3, "Mango lassi 16 oz": 4.5} {
				p := rowNamed(t, r, name).Product()
				if !p.MadeToOrder || p.StockQuantity != 0 || p.Price != price {
					t.Errorf("%s: made to order %v, stock %d, price %v; want true, 0, %v", name, p.MadeToOrder, p.StockQuantity, p.Price, price)
				}
			}
			if notes := strings.Join(r.Notes, " "); !strings.Contains(notes, "2 dishes made to order have a stock figure in your file") {
				t.Errorf("the stock left out is not said: %q", notes)
			}
		})
	}
}

func TestImportMenuColumnPerRow(t *testing.T) {
	src := []byte("Item,Price,Qty,Made to order\n" +
		"Pad thai,12.00,5,yes\n" +
		"Canned soda,2.00,24,no\n" +
		"Spring rolls,6.00,,Y\n" +
		"Chips,1.50,10,\n" +
		"Soup,5.00,,maybe\n")
	r := reviewMenu(t, src, nil, nil)
	if _, mapped := r.Mapping.Columns["madetoorder"]; !mapped {
		t.Fatalf("the column is not recognised: %+v", r.Mapping.Columns)
	}
	want := map[string]struct {
		dish  bool
		stock int
	}{"Pad thai": {true, 0}, "Canned soda": {false, 24}, "Spring rolls": {true, 0}, "Chips": {false, 10}}
	for name, w := range want {
		x := rowNamed(t, r, name)
		if p := x.Product(); x.Outcome != ImportCreate || p.MadeToOrder != w.dish || p.StockQuantity != w.stock {
			t.Errorf("%s: %s, made to order %v, stock %d; want create, %v, %d", name, x.Outcome, p.MadeToOrder, p.StockQuantity, w.dish, w.stock)
		}
	}
	if soup := rowNamed(t, r, "Soup"); soup.Outcome != ImportError || !strings.Contains(soup.Reason, "yes or no") {
		t.Errorf("an unclear cell: %s %q", soup.Outcome, soup.Reason)
	}

	// A blank cell follows the answer for the file; a row's own "no" wins.
	r = reviewMenu(t, src, nil, menuYes())
	if chips, soda := rowNamed(t, r, "Chips").Product(), rowNamed(t, r, "Canned soda").Product(); !chips.MadeToOrder || soda.MadeToOrder || soda.StockQuantity != 24 {
		t.Errorf("chips made to order %v; soda made to order %v with %d", chips.MadeToOrder, soda.MadeToOrder, soda.StockQuantity)
	}

	// The export's own column, made_to_order, reads the same.
	r = reviewMenu(t, []byte("name,price,made_to_order\nPad thai,12,true\nSoda,2,false\n"), nil, nil)
	if !rowNamed(t, r, "Pad thai").Product().MadeToOrder || rowNamed(t, r, "Soda").Product().MadeToOrder {
		t.Error("made_to_order true and false are not read")
	}
}

// A dish sells at once, so its price must come from the file: none is
// made up.
func TestImportMenuDishNeedsItsPrice(t *testing.T) {
	r := reviewMenu(t, []byte("name,price,category\nPad thai,,Mains\nSoup,0,Mains\nRice,2,Sides\n"), nil, menuYes())
	for _, name := range []string{"Pad thai", "Soup"} {
		if x := rowNamed(t, r, name); x.Outcome != ImportError || !strings.Contains(x.Reason, "needs its price") {
			t.Errorf("%s: %s %q", name, x.Outcome, x.Reason)
		}
	}
	if x := rowNamed(t, r, "Rice"); x.Outcome != ImportCreate || x.Product().Price != 2 {
		t.Errorf("rice: %s %v", x.Outcome, x.Product().Price)
	}
	// Stocked products without a price are added as before.
	if r := reviewMenu(t, []byte("name,price,category\nPad thai,,Mains\n"), nil, nil); r.Create != 1 {
		t.Errorf("without the answer: %d to add", r.Create)
	}
}

// A product already in the catalog becomes made to order only when the owner
// ticks it, and it is then a change they see and approve.
func TestImportMenuNeverFlipsAProductSilently(t *testing.T) {
	catalog := []domain.Product{
		{ID: 1, SKU: "CURRY", Name: "Chicken curry plate", Price: 13.50, StockQuantity: 7, Status: domain.ProductStatusActive},
		{ID: 2, SKU: "SOUP", Name: "Soup", Price: 5, MadeToOrder: true, Status: domain.ProductStatusActive},
	}
	src := []byte("sku,name,price,stock\nCURRY,Chicken curry plate,13.50,30\nSOUP,Soup,5,4\n")
	for _, ticked := range [][]string{nil, {"stock"}, {"price", "stock"}} {
		r := reviewMenu(t, src, catalog, menuYes(), ticked...)
		for _, x := range r.Rows {
			if x.Change != nil && (x.Change.MadeToOrder != nil || x.Change.Stock != nil && x.Name == "Soup") {
				t.Errorf("ticked %v: %s changes %+v", ticked, x.Name, x.Change)
			}
		}
	}
	plain := reviewMenu(t, src, catalog, menuYes(), "stock")
	r := reviewMenu(t, src, catalog, menuYes(), "stock", "madetoorder")
	curry := rowNamed(t, r, "Chicken curry plate")
	if curry.Outcome != ImportUpdate || curry.Change.MadeToOrder == nil || *curry.Change.MadeToOrder != [2]bool{false, true} || curry.Change.Stock != nil {
		t.Fatalf("ticked: %s %+v; want made to order and no stock change", curry.Outcome, curry.Change)
	}
	if r.Digest() == "" || r.Digest() == plain.Digest() {
		t.Error("the approval does not cover the change to made to order")
	}
	// "No" for the file never turns a dish into a stocked product; a row's
	// own cell does, when ticked.
	r = reviewMenu(t, src, catalog, menuNo(), "madetoorder")
	if x := rowNamed(t, r, "Soup"); x.Change != nil && x.Change.MadeToOrder != nil {
		t.Errorf("a no for the file changes the soup: %+v", x.Change)
	}
	r = reviewMenu(t, []byte("sku,name,made to order\nSOUP,Soup,no\n"), catalog, nil, "madetoorder")
	if x := rowNamed(t, r, "Soup"); x.Change == nil || x.Change.MadeToOrder == nil || *x.Change.MadeToOrder != [2]bool{true, false} {
		t.Errorf("the soup's own no, ticked: %+v", x.Change)
	}
}

// Through the database: dishes are added with no stock, can be sold, and
// undoing the import removes them; a product turned into a dish is turned
// back. Another business sees and changes nothing.
func TestProductImportMenuMadeToOrder(t *testing.T) {
	ctx, pool, ws, other := importTestDB(t)
	repos := repository.New(pool)
	products := NewProductService(repository.NewProductRepository(repos))
	s := NewProductImports(repository.NewProductImportRepository(repos), products)
	by := domain.User{Email: "o@example.com"}
	count := func(q string, args ...any) (n int) {
		t.Helper()
		if err := pool.QueryRow(ctx, q, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	upload := func(name string, src []byte) domain.ProductImport {
		t.Helper()
		id, err := s.Upload(ctx, ws, by, name, bytes.NewReader(src))
		if err != nil {
			t.Fatal(err)
		}
		return getImport(t, ctx, s, ws, id)
	}
	// Each file goes to a business of its own.
	fresh := func(name string) {
		t.Helper()
		if err := pool.QueryRow(ctx, `INSERT INTO workspaces (name) VALUES ($1) RETURNING id`, name).Scan(&ws); err != nil {
			t.Fatal(err)
		}
	}
	approve := func(i domain.ProductImport) domain.ProductImport {
		t.Helper()
		i = getImport(t, ctx, s, ws, i.ID)
		review, err := s.Review(ctx, i)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Start(ctx, i, i.Revision, review.Digest()); err != nil {
			t.Fatal(err)
		}
		work(t, ctx, s)
		return getImport(t, ctx, s, ws, i.ID)
	}

	for _, f := range []struct {
		name string
		src  []byte
	}{
		{"menu.csv", []byte(menuCSV)},
		{"menu.xlsx", menuBook(t,
			[]string{"Dish", "Price", "Cost", "Stock", "Menu section"},
			[]string{"Chicken curry plate", "13.5", "4.1", "30", "Mains"},
			[]string{"Garlic naan", "3", "0.6", "40", "Sides"},
			[]string{"Mango lassi 16 oz", "4.5", "1.2", "", "Drinks"})},
	} {
		fresh(f.name)
		i := upload(f.name, f.src)
		if err := s.SetMenu(ctx, domain.ProductImport{ID: i.ID, WorkspaceID: other, Mapping: i.Mapping}, true); !errors.Is(err, repository.ErrImportChanged) {
			t.Fatalf("another business answers for the file: %v", err)
		}
		if err := s.SetMenu(ctx, i, true); err != nil {
			t.Fatal(err)
		}
		if count(`SELECT count(*) FROM products WHERE workspace_id = $1`, ws) != 0 {
			t.Fatal("products were added before the owner approved")
		}
		// The page opened before the answer can't approve the new reading.
		if err := s.Start(ctx, i, i.Revision, ""); !errors.Is(err, repository.ErrImportChanged) {
			t.Fatalf("an old page approved it: %v", err)
		}
		i = approve(i)
		if i.Status != domain.ImportDone || i.Created != 3 {
			t.Fatalf("%s: %+v", f.name, i)
		}
		if n := count(`SELECT count(*) FROM products WHERE workspace_id = $1 AND track_stock`, ws); n != 0 {
			t.Fatalf("%s: %d products track stock", f.name, n)
		}
		if n := count(`SELECT count(*) FROM products WHERE workspace_id = $1 AND stock_quantity <> 0`, ws) +
			count(`SELECT count(*) FROM stock_movements WHERE workspace_id = $1`, ws); n != 0 {
			t.Fatalf("%s: dishes got stock: %d", f.name, n)
		}
		list, err := products.ListProducts(ctx, ws)
		if err != nil {
			t.Fatal(err)
		}
		prices := map[string]float64{}
		for _, p := range list {
			prices[p.Name] = p.Price
			if !p.MadeToOrder || p.SellableStock() <= 0 || p.OutOfStock() || p.OnReorderList() {
				t.Errorf("%s: %s can't be sold at once: %+v", f.name, p.Name, p)
			}
		}
		if prices["Chicken curry plate"] != 13.5 || prices["Garlic naan"] != 3 || prices["Mango lassi 16 oz"] != 4.5 {
			t.Errorf("%s: prices %v are not the file's", f.name, prices)
		}
		// A dish sells with no stock at all.
		sale, err := repository.NewOrderRepository(repos).CreateSale(ctx, domain.Order{
			WorkspaceID: ws, WalkIn: true, Status: domain.OrderStatusOpen, CreatedBy: by, OrderDate: list[0].CreatedAt,
			Items: []domain.OrderItem{{ProductID: list[0].ID, Quantity: 2}},
		}, []domain.InvoicePayment{{Amount: 2 * list[0].Price, Method: domain.PayCash}}, 0, list[0].CreatedAt)
		if err != nil {
			t.Fatalf("%s: selling an imported dish: %v", f.name, err)
		}
		if count(`SELECT count(*) FROM stock_movements WHERE workspace_id = $1`, ws) != 0 {
			t.Errorf("%s: the sale moved stock", f.name)
		}
		// Undo removes the dishes nobody sold; the one sold stays.
		if err := s.Undo(ctx, ws, i.ID); err != nil {
			t.Fatal(err)
		}
		work(t, ctx, s)
		if i = getImport(t, ctx, s, ws, i.ID); i.Status != domain.ImportUndone || i.Removed != 2 {
			t.Fatalf("%s: undo %+v", f.name, i)
		}
		if n := count(`SELECT count(*) FROM order_items WHERE order_id = $1`, sale.ID) + count(`SELECT count(*) FROM products WHERE workspace_id = $1`, ws); n != 2 {
			t.Errorf("%s: the sold dish and its sale: %d records", f.name, n)
		}
	}
	fresh("Curry House")

	// A product the business stocks becomes a dish only as approved, and the
	// undo stocks it again.
	curry, err := products.CreateProductAs(ctx, domain.Product{WorkspaceID: ws, SKU: "CURRY", Name: "Chicken curry plate", Price: 13.5, StockQuantity: 6, Status: domain.ProductStatusActive}, by)
	if err != nil {
		t.Fatal(err)
	}
	theirs, err := products.CreateProductAs(ctx, domain.Product{WorkspaceID: other, SKU: "CURRY", Name: "Chicken curry plate", Price: 13.5, StockQuantity: 6, Status: domain.ProductStatusActive}, by)
	if err != nil {
		t.Fatal(err)
	}
	i := upload("menu.csv", []byte("sku,name,price,stock\nCURRY,Chicken curry plate,13.50,30\n"))
	if err := s.SetMenu(ctx, i, true); err != nil {
		t.Fatal(err)
	}
	i = getImport(t, ctx, s, ws, i.ID)
	if err := s.SetUpdates(ctx, i, map[string]bool{"stock": true, "madetoorder": true}); err != nil {
		t.Fatal(err)
	}
	i = getImport(t, ctx, s, ws, i.ID)
	review, err := s.Review(ctx, i)
	if err != nil {
		t.Fatal(err)
	}
	if review.Update != 1 {
		t.Fatalf("%d to update, want 1", review.Update)
	}
	// What was shown without the change to made to order doesn't approve it.
	if err := s.Start(ctx, i, i.Revision, "0"); !errors.Is(err, ErrImportStale) {
		t.Fatalf("approved without seeing it: %v", err)
	}
	if i = approve(i); i.Updated != 1 {
		t.Fatalf("update: %+v", i)
	}
	tracked := func(id int) (track bool, stock int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT track_stock, stock_quantity FROM products WHERE id = $1`, id).Scan(&track, &stock); err != nil {
			t.Fatal(err)
		}
		return
	}
	if track, stock := tracked(curry.ID); track || stock != 6 {
		t.Errorf("after the import: tracks stock %v, %d on record; want false, 6 untouched", track, stock)
	}
	if track, _ := tracked(theirs.ID); !track {
		t.Error("another business's product changed")
	}
	if n := count(`SELECT count(*) FROM product_events WHERE product_id = $1 AND summary LIKE 'Made to order: stock is no longer tracked.%'`, curry.ID); n != 1 {
		t.Errorf("%d history lines for the change", n)
	}
	if err := s.Undo(ctx, ws, i.ID); err != nil {
		t.Fatal(err)
	}
	work(t, ctx, s)
	if i = getImport(t, ctx, s, ws, i.ID); i.Restored != 1 {
		t.Fatalf("undo: %+v", i)
	}
	if track, stock := tracked(curry.ID); !track || stock != 6 {
		t.Errorf("after the undo: tracks stock %v with %d; want true, 6", track, stock)
	}
}
