package services

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand"
	"slices"
	"strings"
	"testing"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// Which product a row of a file means is checked against random catalogs
// and files, whose codes are a few numbers with 0 to 3 zeros in front.

type matchCase struct {
	products []domain.Product
	rows     [][2]string // SKU and UPC
	named    bool        // the file has names
	update   bool
}

func (m matchCase) String() string {
	var b strings.Builder
	for _, p := range m.products {
		fmt.Fprintf(&b, "\n  %s: SKU %s, barcodes %v", p.Name, p.SKU, p.Barcodes)
		for _, k := range p.Packs {
			fmt.Fprintf(&b, ", pack SKU %q barcodes %v", k.SKU, k.Barcodes)
		}
	}
	return fmt.Sprintf("%s\n  updating %v\n%s", b.String(), m.update, m.file())
}

func (m matchCase) file() string {
	b := "SKU,UPC,Price,Stock\n"
	if m.named {
		b = "Name," + b
	}
	for n, r := range m.rows {
		if m.named {
			b += fmt.Sprintf("Row %c,", 'A'+n)
		}
		b += fmt.Sprintf("%s,%s,%d.50,%d\n", r[0], r[1], 5+n, 20+n)
	}
	return b
}

func randomMatch(r *rand.Rand) matchCase {
	bases := []string{"123456", "7654321", "12345678", "223344556", "99887766554", "ab12"}
	r.Shuffle(len(bases), func(i, j int) { bases[i], bases[j] = bases[j], bases[i] })
	bases = bases[:1+r.Intn(3)]
	code := func() string {
		b := bases[r.Intn(len(bases))]
		if b == "ab12" {
			return b
		}
		return strings.Repeat("0", r.Intn(4)) + b
	}
	used := map[string]bool{}
	fresh := func() []string { // the catalog has no code twice as written
		if c := strings.ToUpper(code()); !used[c] {
			used[c] = true
			return []string{c}
		}
		return nil
	}
	m := matchCase{named: r.Intn(4) > 0, update: r.Intn(4) > 0}
	for n := range 2 + r.Intn(4) {
		p := domain.Product{ID: n + 1, WorkspaceID: 1, Name: fmt.Sprintf("Product %d", n+1), SKU: fmt.Sprintf("P-%d", n+1), Price: 2, Cost: 1, StockQuantity: 10, Status: domain.ProductStatusActive}
		if c := fresh(); r.Intn(2) == 0 && c != nil {
			p.SKU = c[0]
		}
		for range r.Intn(3) {
			p.Barcodes = append(p.Barcodes, fresh()...)
		}
		if r.Intn(4) == 0 {
			k := domain.Pack{Name: "Case", Units: 12, Price: 20, Active: true, Barcodes: fresh()}
			if c := fresh(); c != nil {
				k.SKU = c[0]
			}
			p.Packs = []domain.Pack{k}
		}
		m.products = append(m.products, p)
	}
	for range 1 + r.Intn(4) {
		row := [2]string{code(), code()}
		if n := r.Intn(4); n < 2 {
			row[n] = ""
		}
		m.rows = append(m.rows, row)
	}
	return m
}

// sameCode: the same as written, or but for the zeros in front of a barcode.
func sameCode(a, b string) bool {
	return a != "" && b != "" && (strings.EqualFold(a, b) || barcodeKey(a) == barcodeKey(b))
}

// sameNumber: the same but for zeros in front, however short.
func sameNumber(a, b string) bool {
	return a != "" && b != "" && (strings.EqualFold(a, b) || allDigits(a) && allDigits(b) && strings.TrimLeft(a, "0") == strings.TrimLeft(b, "0"))
}

// wrongMatch names the rule that a preview breaks, or is "".
func wrongMatch(m matchCase, rows []ImportRow) string {
	changed := map[int]bool{}
	taken := map[string]bool{} // as written, in the catalog or by a row above
	for _, p := range m.products {
		for _, c := range productCodes(p) {
			taken[strings.ToUpper(c)] = true
		}
		for _, k := range p.Packs {
			for _, c := range append([]string{k.SKU}, k.Barcodes...) {
				taken[strings.ToUpper(c)] = true
			}
		}
	}
	delete(taken, "")
	for n, row := range rows {
		var codes []string
		for _, c := range m.rows[n] {
			if c != "" {
				codes = append(codes, c)
			}
		}
		has := func(of []string, same func(a, b string) bool) bool {
			return slices.ContainsFunc(of, func(a string) bool {
				return slices.ContainsFunc(codes, func(b string) bool { return same(a, b) })
			})
		}
		match := map[int]bool{} // by exact SKU, or barcode but for zeros
		claims, packed, nearPack := 0, false, false
		for _, p := range m.products {
			match[p.ID] = has([]string{p.SKU}, strings.EqualFold) || has(p.Barcodes, sameCode)
			if has(productCodes(p), sameNumber) {
				claims++
			}
			for _, k := range p.Packs {
				packed = packed || has(append([]string{k.SKU}, k.Barcodes...), sameCode)
				nearPack = nearPack || has(append([]string{k.SKU}, k.Barcodes...), sameNumber)
			}
		}
		switch row.Outcome {
		case ImportUpdate:
			id := row.Change.ProductID
			switch {
			case !m.update:
				return "changes a product with updates off"
			case !match[id]:
				return "changes a product that has none of its codes"
			case claims > 1:
				return "changes a product though another has a claim to a code"
			case nearPack:
				return "changes a product though a pack has a claim to a code"
			case changed[id]:
				return "changes a product a second time"
			}
			changed[id] = true
		case ImportCreate:
			for _, c := range codes {
				if taken[strings.ToUpper(c)] {
					return "is shown as added, but its code is taken as written, so the worker skips it"
				}
			}
			switch {
			case slices.Contains(slices.Collect(maps.Values(match)), true):
				return "adds a second product with a code that is taken but for zeros"
			case packed:
				return "adds a product with the code of a pack but for zeros"
			}
			for _, c := range codes {
				taken[strings.ToUpper(c)] = true
			}
		default:
			if row.Reason == "" {
				return "changes nothing and doesn't say why"
			}
		}
	}
	return ""
}

func productCodes(p domain.Product) []string { return append([]string{p.SKU}, p.Barcodes...) }

type fixedCatalog struct {
	repository.ProductRepository
	products []domain.Product
}

func (f fixedCatalog) List(context.Context, int) ([]domain.Product, error) { return f.products, nil }

func previewMatch(m matchCase) ([]ImportRow, error) {
	ctx := context.Background()
	file, err := readUploaded(ctx, strings.NewReader(m.file()))
	if err != nil {
		return nil, err
	}
	columns := ImportMapping{}
	if m.update {
		columns.Update = map[string]bool{"price": true, "stock": true}
	}
	mapping, _ := json.Marshal(columns)
	s := NewProductImports(nil, NewProductService(fixedCatalog{products: m.products}))
	out, err := s.Review(ctx, domain.ProductImport{WorkspaceID: 1, File: file, Mapping: mapping})
	if err == nil && len(out.Rows) != len(m.rows) {
		err = fmt.Errorf("%d rows for %d", len(out.Rows), len(m.rows))
	}
	return out.Rows, err
}

// smaller are m with one thing left out.
func (m matchCase) smaller() (out []matchCase) {
	for n := range m.rows {
		x := m
		x.rows = slices.Delete(slices.Clone(m.rows), n, n+1)
		if len(x.rows) > 0 {
			out = append(out, x)
		}
		for k := range 2 {
			if m.rows[n][k] != "" && m.rows[n][1-k] != "" {
				x := m
				x.rows = slices.Clone(m.rows)
				x.rows[n][k] = ""
				out = append(out, x)
			}
		}
	}
	for n, p := range m.products {
		with := func(q ...domain.Product) {
			x := m
			x.products = slices.Replace(slices.Clone(m.products), n, n+1, q...)
			out = append(out, x)
		}
		with()
		for b := range p.Barcodes {
			q := p
			q.Barcodes = slices.Delete(slices.Clone(p.Barcodes), b, b+1)
			with(q)
		}
		if p.Packs != nil {
			q := p
			q.Packs = nil
			with(q)
		}
	}
	return out
}

func TestImportMatching(t *testing.T) {
	r := rand.New(rand.NewSource(1414))
	found := map[string]bool{}
	outcomes := map[string]int{}
	for range 5_000 {
		m := randomMatch(r)
		rows, err := previewMatch(m)
		if err != nil {
			t.Fatalf("%v:%v", err, m)
		}
		for _, x := range rows {
			outcomes[fmt.Sprint(x.Outcome)]++
		}
		wrong := wrongMatch(m, rows)
		if wrong == "" || found[wrong] {
			continue
		}
		found[wrong] = true
		for again := true; again; {
			again = false
			for _, x := range m.smaller() {
				if rows, err := previewMatch(x); err == nil && wrongMatch(x, rows) == wrong {
					m, again = x, true
					break
				}
			}
		}
		t.Errorf("A row %s:%v", wrong, m)
	}
	for _, o := range []string{fmt.Sprint(ImportCreate), fmt.Sprint(ImportUpdate), fmt.Sprint(ImportSkip), fmt.Sprint(ImportError)} {
		if outcomes[o] < 500 {
			t.Errorf("only %d rows with outcome %s", outcomes[o], o)
		}
	}
}

// The worker does what the preview showed, no more and no less.
func TestImportMatchingWorker(t *testing.T) {
	ctx, pool, ws, _ := importTestDB(t)
	q := repository.New(pool)
	products := NewProductService(repository.NewProductRepository(q))
	s := NewProductImports(repository.NewProductImportRepository(q), products)
	by := domain.User{Email: "o@example.com"}
	catalog := func() map[int]string {
		t.Helper()
		all, err := products.ListProducts(ctx, ws)
		if err != nil {
			t.Fatal(err)
		}
		out := map[int]string{}
		for _, p := range all {
			out[p.ID] = fmt.Sprintf("%s %s %v price %d cost %d stock %d", p.Name, p.SKU, p.Barcodes, domain.Cents(p.Price), domain.Cents(p.Cost), p.StockQuantity)
		}
		return out
	}
	r := rand.New(rand.NewSource(1391))
	failures := 0
	for round := 0; round < 200 && failures < 5; round++ {
		if _, err := pool.Exec(ctx, `DELETE FROM products WHERE workspace_id = $1`, ws); err != nil {
			t.Fatal(err)
		}
		m := randomMatch(r)
		for n, p := range m.products {
			packs := p.Packs
			p.ID, p.WorkspaceID, p.Packs = 0, ws, nil
			made, err := products.CreateProductAs(ctx, p, by)
			if err != nil {
				t.Fatalf("%v:%v", err, m)
			}
			for _, k := range packs {
				if _, err := products.SavePack(ctx, ws, made.ID, PackInput{Name: k.Name, Units: k.Units, Price: k.Price, SKU: k.SKU, Barcodes: k.Barcodes, Active: true}, by, true); err != nil {
					t.Fatalf("%v:%v", err, m)
				}
			}
			m.products[n].ID = made.ID
		}
		id, err := s.Upload(ctx, ws, by, "list.csv", strings.NewReader(m.file()))
		if err != nil {
			t.Fatal(err)
		}
		if err := s.SetUpdates(ctx, getImport(t, ctx, s, ws, id), map[string]bool{"price": m.update, "stock": m.update}); err != nil {
			t.Fatal(err)
		}
		i := getImport(t, ctx, s, ws, id)
		review, err := s.Review(ctx, i)
		if err != nil {
			t.Fatal(err)
		}
		if wrong := wrongMatch(m, review.Rows); wrong != "" {
			t.Errorf("A row %s:%v", wrong, m)
			failures++
		}
		want := catalog()
		for _, row := range review.Rows {
			if c := row.Change; row.Outcome == ImportUpdate {
				old := want[c.ProductID]
				want[c.ProductID] = old[:strings.Index(old, " price ")] + fmt.Sprintf(" price %d cost 100 stock %d", c.Price[1], c.Stock[1])
			}
		}
		if err := s.Start(ctx, i, i.Revision, review.Digest(), false); err != nil {
			t.Fatal(err)
		}
		work(t, ctx, s)
		got, done := catalog(), getImport(t, ctx, s, ws, id)
		for id, w := range want {
			if got[id] != w {
				t.Errorf("the worker left %q, the preview showed %q:%v", got[id], w, m)
				failures++
			}
		}
		if done.Status != domain.ImportDone || done.Created != review.Create || done.Updated != review.Update || done.Skipped != review.Skip || done.Failed != review.Errors || len(got) != len(want)+review.Create {
			t.Errorf("the worker added %d, updated %d, skipped %d, failed %d; the preview showed %d, %d, %d, %d:%v", done.Created, done.Updated, done.Skipped, done.Failed, review.Create, review.Update, review.Skip, review.Errors, m)
			failures++
		}
	}
}
