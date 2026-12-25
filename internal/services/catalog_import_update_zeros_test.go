package services

import (
	"context"
	"strings"
	"testing"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// A list changes the product its code stands for, whatever zeros either
// side puts in front, never another one or a second copy.
func TestImportUpdatesWhateverTheZeros(t *testing.T) {
	ctx, pool, ws, _ := importTestDB(t)
	q := repository.New(pool)
	products := NewProductService(repository.NewProductRepository(q))
	s := NewProductImports(repository.NewProductImportRepository(q), products)
	by := domain.User{Email: "o@example.com"}
	cola, err := products.CreateProductAs(ctx, domain.Product{WorkspaceID: ws, SKU: "COLA", Name: "Cola", Price: 2, Cost: 1, Barcodes: []string{"0012000001291"}}, by)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := products.SavePack(ctx, ws, cola.ID, PackInput{Name: "Case", Units: 12, Price: 20, SKU: "COLA-12", Barcodes: []string{"0012000009990"}, Active: true}, by, true); err != nil {
		t.Fatal(err)
	}
	review := func(src string, updates ...string) ImportReview {
		t.Helper()
		id, err := s.Upload(ctx, ws, by, "list.csv", strings.NewReader(src))
		if err != nil {
			t.Fatal(err)
		}
		if len(updates) > 0 {
			on := map[string]bool{}
			for _, f := range updates {
				on[f] = true
			}
			if err := s.SetUpdates(ctx, getImport(t, ctx, s, ws, id), on); err != nil {
				t.Fatal(err)
			}
		}
		r, err := s.Review(ctx, getImport(t, ctx, s, ws, id))
		if err != nil {
			t.Fatal(err)
		}
		return r
	}

	r := review("Name,UPC,Price\nCola,012000001291,2.50\n", "price")
	if r.Update != 1 || r.Create != 0 || r.Rows[0].Change.ProductID != cola.ID || *r.Rows[0].Change.Price != [2]int64{200, 250} {
		t.Errorf("fewer zeros: %+v", r.Rows)
	}
	// One number, two products: neither is changed, whichever way it is written.
	for name, code := range map[string]string{"Blue Soda": "055500001111", "Red Soda": "0055500001111"} {
		if _, err := products.CreateProductAs(ctx, domain.Product{WorkspaceID: ws, SKU: strings.ReplaceAll(name, " ", "-"), Name: name, Price: 2, Barcodes: []string{code}}, by); err != nil {
			t.Fatal(err)
		}
	}
	for _, code := range []string{"55500001111", "055500001111", "0055500001111", "00055500001111"} {
		r := review("Name,UPC,Price,Stock\nBlue Soda,"+code+",9.00,77\n", "price", "stock")
		if r.Update != 0 || r.Create != 0 || !strings.Contains(r.Rows[0].Reason, "belong to different products") {
			t.Errorf("%s of two products: %+v", code, r.Rows)
		}
	}
	// The same when the number is one's SKU and the other's barcode, in
	// either column of the file.
	for _, p := range []domain.Product{
		{SKU: "0087654321", Name: "Cedar Soda"}, {SKU: "DATE", Name: "Date Soda", Barcodes: []string{"087654321"}},
		{SKU: "12345678", Name: "Anvil Soda"}, {SKU: "BRICK", Name: "Brick Soda", Barcodes: []string{"0012345678"}},
	} {
		p.WorkspaceID, p.Price = ws, 2
		if _, err := products.CreateProductAs(ctx, p, by); err != nil {
			t.Fatal(err)
		}
	}
	for _, column := range []string{"SKU", "UPC"} {
		for _, code := range []string{"87654321", "087654321", "0087654321", "12345678", "012345678", "0012345678", "000012345678"} {
			r := review("Name,"+column+",Price,Stock\nAnvil Soda,"+code+",9.00,77\n", "price", "stock")
			if r.Update != 0 || r.Create != 0 || !strings.Contains(r.Rows[0].Reason, "belong to different products") {
				t.Errorf("%s %s of two products: %+v", column, code, r.Rows)
			}
		}
	}
	// A new product whose SKU differs from another's only by zeros in front
	// is added, and never changes the other, in either order.
	if _, err := products.CreateProductAs(ctx, domain.Product{WorkspaceID: ws, SKU: "22334455", Name: "Gin Soda", Price: 2, StockQuantity: 10}, by); err != nil {
		t.Fatal(err)
	}
	const hop, gin = "Hop Soda,0022334455,9,77\n", "Gin Soda,22334455,3,5\n"
	for order, src := range []string{hop + gin, gin + hop} {
		r := review("Name,SKU,Price,Stock\n"+src, "price", "stock")
		h, g := r.Rows[order], r.Rows[1-order]
		if h.Outcome != ImportCreate || g.Outcome != ImportUpdate || *g.Change.Price != [2]int64{200, 300} || *g.Change.Stock != [2]int64{10, 5} {
			t.Errorf("order %d: %+v", order, r.Rows)
		}
	}
	for _, column := range []string{"SKU", "UPC"} {
		if r := review("Name,"+column+",Price\nHop Soda,0022334455,9\n", "price"); r.Update != 0 {
			t.Errorf("Hop Soda by %s changes another product: %+v", column, r.Rows)
		}
	}
	// Two such SKUs in the catalog: no spelling is certain, or a third product.
	for _, sku := range []string{"00123456789", "123456789"} {
		if _, err := products.CreateProductAs(ctx, domain.Product{WorkspaceID: ws, SKU: sku, Name: "Soda " + sku, Price: 2}, by); err != nil {
			t.Fatal(err)
		}
	}
	for _, sku := range []string{"123456789", "0123456789", "00123456789"} {
		if r := review("Name,SKU,Price\nSoda,"+sku+",9\n", "price"); r.Update != 0 || r.Create != 0 {
			t.Errorf("%s of two products: %+v", sku, r.Rows)
		}
	}
	// The case's code is not one can's, with or without its zeros.
	for _, updates := range [][]string{nil, {"price"}} {
		if r := review("Name,UPC,Price\nCola case,012000009990,20\n", updates...); r.Create != 0 || r.Update != 0 {
			t.Errorf("the code of a case, updating %v: %+v", updates, r.Rows)
		}
	}
	// A price list without names, of a supplier or of the shop: no price is
	// taken from it before the owner says which one it is.
	const unclear = "UPC,Case Pack,Price,MSRP\n012000001291,12,1.10,2.79\n"
	r = review(unclear, "price")
	if r.Update != 0 || r.Create != 0 || r.NeedsName || !strings.Contains(r.Rows[0].Reason, "choose the one your customers pay") {
		t.Errorf("unclear price: %+v needs name %v", r.Rows, r.NeedsName)
	}
	id, err := s.Upload(context.Background(), ws, by, "list.csv", strings.NewReader(unclear))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetColumns(ctx, ws, id, ImportMapping{Custom: true, Update: map[string]bool{"price": true}, Columns: map[string]int{"barcode": 0, "price": 3}}); err != nil {
		t.Fatal(err)
	}
	if r, err = s.Review(ctx, getImport(t, ctx, s, ws, id)); err != nil || r.Update != 1 || *r.Rows[0].Change.Price != [2]int64{200, 279} {
		t.Errorf("chosen price: %+v %v", r.Rows, err)
	}
	// Turning an update on or off with the same columns is a change.
	for _, on := range []bool{false, true} {
		if err := s.SetUpdates(ctx, getImport(t, ctx, s, ws, id), map[string]bool{"price": on}); err != nil {
			t.Fatal(err)
		}
		if r, err = s.Review(ctx, getImport(t, ctx, s, ws, id)); err != nil || (r.Update == 1) != on {
			t.Errorf("updates %v: %+v %v", on, r.Rows, err)
		}
	}
}
