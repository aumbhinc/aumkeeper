package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"aumkeeper/internal/domain"
)

// pricedShops is shop A with prices and costs, and shop B with a product
// of the same name at other figures.
func pricedShops() *fakeCatalog {
	active := domain.ProductStatusActive
	return &fakeCatalog{byWorkspace: map[int][]domain.Product{
		shopA: {
			{ID: 1, WorkspaceID: shopA, Name: "Coffee Beans 1kg", SKU: "CB-1", Status: active, Price: 10, Cost: 6},
			{ID: 2, WorkspaceID: shopA, Name: "Green Tea", Status: active, Price: 10, Cost: 6, Barcodes: []string{"0123456789012"},
				Packs: []domain.Pack{{ID: 7, ProductID: 2, Name: "Case of 12", Units: 12, Active: true, SKU: "GT-CASE"}}},
			{ID: 3, WorkspaceID: shopA, Name: "Black Tea", Status: active, Price: 8},
			{ID: 4, WorkspaceID: shopA, Name: "Old Mug", Status: domain.ProductStatusArchived, Price: 5, Cost: 2},
			{ID: 5, WorkspaceID: shopA, Name: "Paper Bag", Status: active, Cost: 0.1},
		},
		shopB: {
			{ID: 90, WorkspaceID: shopB, Name: "Secret Blend", SKU: "SB-9", Status: active, Price: 50, Cost: 5},
		},
	}}
}

func invLine(desc string, qty int, cost float64, perCase int) map[string]any {
	return map[string]any{"description": desc, "quantity": qty, "unit_cost": cost, "units_per_case": perCase}
}

func invoiceAns(t *testing.T, lines ...any) string {
	return ans(t, map[string]any{"intent": "supplier_invoice", "invoice": map[string]any{"supplier": "Rivera Wholesale", "lines": lines}})
}

func routeInvoice(t *testing.T, actor Actor, c *fakeCatalog, lines ...any) Result {
	t.Helper()
	m := &fakeModel{answer: invoiceAns(t, lines...)}
	return router(m, c).Route(context.Background(), actor, Command{Text: "enter this invoice", InvoiceText: "invoice text"})
}

// The issue's own example: at $10 retail a cost going from $6 to $7 is a
// margin drop from 40% to 30%, and it is flagged.
func TestInvoiceFlagsMarginDrop(t *testing.T) {
	got := routeInvoice(t, owner, pricedShops(), invLine("Coffee Beans 1kg", 5, 7, 0))
	if got.Kind != KindInvoiceDraft || got.Invoice == nil || len(got.Invoice.Lines) != 1 {
		t.Fatalf("got %+v", got)
	}
	l := got.Invoice.Lines[0]
	want := &InvoiceMatch{ProductID: 1, Name: "Coffee Beans 1kg", SKU: "CB-1", Units: 5, Price: 10,
		OldUnitCost: ptr(6.0), NewUnitCost: 7, OldMargin: ptr(40.0), NewMargin: ptr(30.0), Flags: []string{FlagMarginDrop}}
	if l.Status != InvoiceMatched || !reflect.DeepEqual(l.Match, want) {
		t.Fatalf("line = %+v, match = %+v, want %+v", l, l.Match, want)
	}
	if l.Check != "Margin drops from 40% to 30% at the $10.00 retail price." {
		t.Fatalf("check = %q", l.Check)
	}
	if got.Invoice.MarginDrops != 1 || got.Invoice.Unresolved != 0 {
		t.Fatalf("counts = %d drops, %d unresolved", got.Invoice.MarginDrops, got.Invoice.Unresolved)
	}
	if !strings.Contains(got.Message, "before anything is received") || !strings.Contains(got.Message, "1 margin drops") {
		t.Fatalf("message = %q", got.Message)
	}
}

// A cost that stays the same, or falls, is not flagged.
func TestInvoiceSameOrLowerCostIsNotFlagged(t *testing.T) {
	got := routeInvoice(t, owner, pricedShops(), invLine("Coffee Beans 1kg", 5, 6, 0), invLine("Green Tea", 3, 5.5, 1))
	if got.Kind != KindInvoiceDraft || got.Invoice.MarginDrops != 0 {
		t.Fatalf("got %+v", got)
	}
	for _, l := range got.Invoice.Lines {
		if l.Status != InvoiceMatched || len(l.Match.Flags) != 0 || l.Check != "" {
			t.Fatalf("line %+v match %+v", l, l.Match)
		}
	}
	// A "case" of one is a single unit.
	if tea := got.Invoice.Lines[1]; tea.UnitsPerCase != 0 || tea.Match.Units != 3 || *tea.Match.NewMargin != 45 {
		t.Fatalf("tea = %+v match %+v", tea, tea.Match)
	}
}

// Cases become single units on the server: 2 cases of 12 at $84 a case
// are 24 units at $7.00 each.
func TestInvoiceConvertsCasesToUnits(t *testing.T) {
	got := routeInvoice(t, owner, pricedShops(),
		invLine("Green Tea", 2, 84, 12),
		invLine("Black Tea", 1, 10, 3))
	if got.Kind != KindInvoiceDraft {
		t.Fatalf("got %+v", got)
	}
	tea := got.Invoice.Lines[0]
	if tea.Quantity != 2 || tea.UnitCost != 84 || tea.UnitsPerCase != 12 {
		t.Fatalf("the printed line changed: %+v", tea)
	}
	m := tea.Match
	if m == nil || m.Units != 24 || m.NewUnitCost != 7 || m.Pack != "Case of 12" || *m.OldMargin != 40 || *m.NewMargin != 30 ||
		!slices.Contains(m.Flags, FlagMarginDrop) {
		t.Fatalf("tea match = %+v", m)
	}
	// $10 for a case of 3 does not divide evenly: the unit cost keeps four
	// decimals and the margin comes from the whole case ($24 retail).
	black := got.Invoice.Lines[1].Match
	if black == nil || black.Units != 3 || black.NewUnitCost != 3.3333 || black.Pack != "" {
		t.Fatalf("black tea match = %+v", black)
	}
	if black.OldUnitCost != nil || black.OldMargin != nil || *black.NewMargin != 58.3 || len(black.Flags) != 0 {
		t.Fatalf("black tea has no cost on file: %+v", black)
	}
}

// Stored costs keep four decimals (#572). Black Tea retails at $8.00; a
// case of 3 at $10.00 is $3.3333 a unit. With that same cost on file
// nothing changed, so nothing is flagged; a real rise or fall is judged on
// the unit costs at four decimals.
func TestInvoiceFractionalCentCost(t *testing.T) {
	c := pricedShops()
	for i := range c.byWorkspace[shopA] {
		if c.byWorkspace[shopA][i].ID == 3 {
			c.byWorkspace[shopA][i].Cost = 3.3333
		}
	}
	got := routeInvoice(t, owner, c,
		invLine("Black Tea", 1, 10, 3),
		invLine("Black Tea", 1, 10.5, 3),
		invLine("Black Tea", 1, 9, 3))
	if got.Kind != KindInvoiceDraft || len(got.Invoice.Lines) != 3 {
		t.Fatalf("got %+v", got)
	}
	same := got.Invoice.Lines[0]
	if same.Status != InvoiceMatched || len(same.Match.Flags) != 0 || same.Check != "" ||
		*same.Match.OldUnitCost != 3.3333 || same.Match.NewUnitCost != 3.3333 ||
		*same.Match.OldMargin != 58.3 || *same.Match.NewMargin != 58.3 {
		t.Fatalf("unchanged cost: %+v", same.Match)
	}
	// $10.50 for 3 is $3.5000 a unit: 58.3% falls to 56.3%.
	up := got.Invoice.Lines[1]
	if !reflect.DeepEqual(up.Match.Flags, []string{FlagMarginDrop}) || *up.Match.OldUnitCost != 3.3333 || up.Match.NewUnitCost != 3.5 ||
		*up.Match.OldMargin != 58.3 || *up.Match.NewMargin != 56.3 ||
		up.Check != "Margin drops from 58.3% to 56.3% at the $8.00 retail price." {
		t.Fatalf("rise: %+v check %q", up.Match, up.Check)
	}
	down := got.Invoice.Lines[2]
	if len(down.Match.Flags) != 0 || down.Match.NewUnitCost != 3 || *down.Match.NewMargin != 62.5 || down.Check != "" {
		t.Fatalf("fall: %+v", down.Match)
	}
	if got.Invoice.MarginDrops != 1 {
		t.Fatalf("margin drops = %d", got.Invoice.MarginDrops)
	}
}

// Ambiguous and unknown lines are reported, never guessed.
func TestInvoiceAmbiguousAndUnknownLinesAreNotGuessed(t *testing.T) {
	got := routeInvoice(t, owner, pricedShops(), invLine("Tea", 4, 5, 0), invLine("Widget 9000", 1, 2, 0), invLine("Old Mug", 1, 2, 0))
	if got.Kind != KindInvoiceDraft || got.Invoice.Unresolved != 3 {
		t.Fatalf("got %+v invoice %+v", got, got.Invoice)
	}
	tea := got.Invoice.Lines[0]
	wantChoices := []InvoiceChoice{{ProductID: 2, Name: "Green Tea"}, {ProductID: 3, Name: "Black Tea"}}
	if tea.Status != InvoiceAmbiguous || tea.Match != nil || !reflect.DeepEqual(tea.Choices, wantChoices) ||
		!strings.Contains(tea.Check, "Green Tea, Black Tea") {
		t.Fatalf("tea = %+v", tea)
	}
	for _, l := range got.Invoice.Lines[1:] {
		// Old Mug is archived, so it is not a product to restock here.
		if l.Status != InvoiceUnmatched || l.Match != nil || len(l.Choices) != 0 || l.Check == "" {
			t.Fatalf("%s = %+v", l.Description, l)
		}
	}
	if !strings.Contains(got.Message, "3 lines need their product chosen") {
		t.Fatalf("message = %q", got.Message)
	}
}

// Suppliers print codes and longer descriptions than the catalog name.
func TestInvoiceMatchesCodesAndLongDescriptions(t *testing.T) {
	for _, tc := range []struct {
		desc string
		want int
	}{
		{"CB-1 COFFEE BN WHOLE", 1},        // the product's SKU
		{"Tea (0123456789012)", 2},         // a barcode beats the ambiguous word
		{"GT-CASE grn tea", 2},             // a pack's SKU
		{"Green Tea 100ct box", 2},         // the whole name inside the description
		{"coffee beans", 1},                // part of the name, as for a sale
		{"GREEN  tea", 2},                  // case and spacing
		{"Tea 12 pack", 0},                 // "12" is not a code, and no whole name is here
		{"Secret Blend", 0},                // another business's product
		{"SB-9", 0},                        // and its SKU
		{"Organic Green Tea Black Tea", 0}, // names of two products: ambiguous
	} {
		got := routeInvoice(t, owner, pricedShops(), invLine(tc.desc, 1, 1, 0))
		if got.Kind != KindInvoiceDraft {
			t.Fatalf("%q: %+v", tc.desc, got)
		}
		l := got.Invoice.Lines[0]
		id := 0
		if l.Match != nil {
			id = l.Match.ProductID
		}
		if id != tc.want || (tc.want == 0) != (l.Status != InvoiceMatched) {
			t.Fatalf("%q matched product %d (%s), want %d", tc.desc, id, l.Status, tc.want)
		}
	}
}

// A description is matched to a name by whole words only, never by a
// fragment of a word.
func TestInvoiceNameMatchNeedsWholeWords(t *testing.T) {
	active := domain.ProductStatusActive
	steak := domain.Product{ID: 11, WorkspaceID: shopA, Name: "Steak Sauce", SKU: "SS-77", Status: active, Price: 10, Cost: 6}
	black := domain.Product{ID: 12, WorkspaceID: shopA, Name: "Black Tea", Status: active, Price: 10, Cost: 6}
	green := domain.Product{ID: 13, WorkspaceID: shopA, Name: "Green Tea", Status: active, Price: 10, Cost: 6}
	shop := func(ps ...domain.Product) *fakeCatalog {
		return &fakeCatalog{byWorkspace: map[int][]domain.Product{shopA: ps}}
	}
	for _, tc := range []struct {
		name   string
		desc   string
		c      *fakeCatalog
		status string
		want   int
	}{
		{"fragment of a word", "Tea", shop(steak), InvoiceUnmatched, 0},
		{"whole name", "Black Tea", shop(black, steak), InvoiceMatched, 12},
		{"two whole-word hits", "Tea", shop(black, green), InvoiceAmbiguous, 0},
		{"code", "SS-77 sauce", shop(steak), InvoiceMatched, 11},
	} {
		got := routeInvoice(t, owner, tc.c, invLine(tc.desc, 1, 7, 0))
		if got.Kind != KindInvoiceDraft {
			t.Fatalf("%s: %+v", tc.name, got)
		}
		l := got.Invoice.Lines[0]
		id := 0
		if l.Match != nil {
			id = l.Match.ProductID
		}
		if l.Status != tc.status || id != tc.want {
			t.Fatalf("%s: status %s product %d, want %s %d", tc.name, l.Status, id, tc.status, tc.want)
		}
		if tc.status != InvoiceMatched && (l.Match != nil || l.Check == "") {
			t.Fatalf("%s: line = %+v", tc.name, l)
		}
	}
}

// Costs and margins come only from the actor's own workspace.
func TestInvoiceMatchStaysInTheActorsWorkspace(t *testing.T) {
	c := pricedShops()
	got := routeInvoice(t, ownerB, c, invLine("Coffee Beans 1kg", 1, 7, 0), invLine("Secret Blend", 2, 6, 0))
	if got.Kind != KindInvoiceDraft || !reflect.DeepEqual(c.reads, []int{shopB}) {
		t.Fatalf("got %+v, read %v", got, c.reads)
	}
	if l := got.Invoice.Lines[0]; l.Status != InvoiceUnmatched || l.Match != nil {
		t.Fatalf("shop B matched shop A's product: %+v", l)
	}
	if m := got.Invoice.Lines[1].Match; m == nil || m.ProductID != 90 || *m.OldUnitCost != 5 || *m.OldMargin != 90 || *m.NewMargin != 88 {
		t.Fatalf("secret blend = %+v", m)
	}
}

// Members never reach the catalog's costs through an invoice.
func TestInvoiceMatchIsForOwnersAndAdmins(t *testing.T) {
	for _, tc := range []struct {
		actor Actor
		cmd   Command
		want  Kind
		reads int
	}{
		{member, Command{Text: "received 5 coffee beans at 7"}, KindDenied, 0},
		{member, Command{Text: "enter this", InvoiceText: "5 x Coffee Beans 1kg @ 7"}, KindDenied, 0},
		{Actor{WorkspaceID: shopA, UserID: 8, Role: "viewer"}, Command{Text: "received 5 coffee beans at 7"}, KindDenied, 0},
		{admin, Command{Text: "received 5 coffee beans at 7"}, KindInvoiceDraft, 1},
	} {
		c := pricedShops()
		m := &fakeModel{answer: invoiceAns(t, invLine("Coffee Beans 1kg", 5, 7, 0))}
		got := router(m, c).Route(context.Background(), tc.actor, tc.cmd)
		if got.Kind != tc.want || len(c.reads) != tc.reads {
			t.Fatalf("%s %+v: kind %s, catalog reads %v", tc.actor.Role, tc.cmd, got.Kind, c.reads)
		}
		if got.Kind == KindDenied && got.Invoice != nil {
			t.Fatalf("denied result carries the invoice: %+v", got.Invoice)
		}
	}
}

// A cost at or above the retail price, and a product with no price or no
// cost on file, are each said plainly.
func TestInvoiceBelowCostAndMissingFigures(t *testing.T) {
	got := routeInvoice(t, owner, pricedShops(),
		invLine("Coffee Beans 1kg", 1, 10, 0),
		invLine("Paper Bag", 100, 0.12, 0),
		invLine("Black Tea", 2, 0, 0))
	if got.Kind != KindInvoiceDraft {
		t.Fatalf("got %+v", got)
	}
	beans := got.Invoice.Lines[0]
	if !reflect.DeepEqual(beans.Match.Flags, []string{FlagMarginDrop, FlagBelowCost}) || *beans.Match.NewMargin != 0 ||
		beans.Check != "This cost is at or above the $10.00 retail price of Coffee Beans 1kg." {
		t.Fatalf("beans = %+v match %+v", beans, beans.Match)
	}
	bag := got.Invoice.Lines[1]
	if !reflect.DeepEqual(bag.Match.Flags, []string{FlagNoPrice}) || bag.Match.OldMargin != nil || bag.Match.NewMargin != nil ||
		*bag.Match.OldUnitCost != 0.1 || bag.Match.NewUnitCost != 0.12 || !strings.Contains(bag.Check, "no retail price") {
		t.Fatalf("bag = %+v match %+v", bag, bag.Match)
	}
	// Free goods: no cost on file before, 100% now, nothing to flag.
	free := got.Invoice.Lines[2]
	if free.Match.OldUnitCost != nil || *free.Match.NewMargin != 100 || len(free.Match.Flags) != 0 || free.Check != "" {
		t.Fatalf("free = %+v match %+v", free, free.Match)
	}
	if got.Invoice.MarginDrops != 1 {
		t.Fatalf("margin drops = %d", got.Invoice.MarginDrops)
	}
}

// A case size the model could not have read is asked about before the
// catalog is touched; a catalog failure is a retry, not a draft.
func TestInvoiceBadCaseSizeAndCatalogFailure(t *testing.T) {
	for _, per := range []int{-1, maxCaseUnits + 1} {
		c := pricedShops()
		got := routeInvoice(t, owner, c, invLine("Green Tea", 1, 84, per))
		if got.Kind != KindClarify || got.Invoice != nil || len(c.reads) != 0 {
			t.Fatalf("units per case %d: %+v, reads %v", per, got, c.reads)
		}
	}
	c := pricedShops()
	c.err = errors.New("database is down")
	if got := routeInvoice(t, owner, c, invLine("Green Tea", 1, 84, 12)); got.Kind != KindError || !got.Retry || got.Invoice != nil {
		t.Fatalf("catalog failure: %+v", got)
	}
}

// The draft is JSON the command bar reads; these names are its contract.
func TestInvoiceDraftJSON(t *testing.T) {
	got := routeInvoice(t, owner, pricedShops(), invLine("Green Tea", 2, 84, 12))
	b, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"kind":"invoice_draft"`, `"units_per_case":12`, `"status":"matched"`, `"units":24`, `"price":10`,
		`"old_unit_cost":6`, `"new_unit_cost":7`, `"old_margin":40`, `"new_margin":30`, `"flags":["margin_drop"]`,
		`"unresolved":0`, `"margin_drops":1`, `"pack":"Case of 12"`,
	} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("missing %s in %s", want, b)
		}
	}
}

// A case size comes only from what the invoice says (#1743). A pack's code on
// the line, of a pack still sold or an archived one, gives none: 24 single
// units at $2.08 would become 24 cases. At or above the price such a line is
// flagged, so the purchase form leaves it out and lists it.
func TestInvoicePackCodeGivesNoCaseSize(t *testing.T) {
	c := &fakeCatalog{byWorkspace: map[int][]domain.Product{shopA: {{ID: 1, WorkspaceID: shopA, Name: "Ginger soda", Status: domain.ProductStatusActive, Price: 2, Cost: 1.9,
		Packs: []domain.Pack{{ID: 7, ProductID: 1, Name: "Case of 12", Units: 12, Active: true, SKU: "GS-CASE", Barcodes: []string{"0123456789012"}},
			{ID: 8, ProductID: 1, Name: "Case of 24", Units: 24, SKU: "GS-OLD"}}}}}}
	got := routeInvoice(t, owner, c, invLine("GS-CASE", 24, 2.08, 0), invLine("0123456789012", 24, 2.08, 0), invLine("GS-OLD", 2, 25, 0))
	if got.Kind != KindInvoiceDraft {
		t.Fatalf("got %+v", got)
	}
	for i, units := range []int{24, 24, 2} {
		l := got.Invoice.Lines[i]
		if l.Match == nil || l.UnitsPerCase != 0 || l.Match.Units != units || l.Match.Pack != "" || l.Match.NewUnitCost != l.UnitCost || !slices.Contains(l.Match.Flags, FlagBelowCost) || l.Check == "" {
			t.Errorf("line %d: %+v, match %+v", i, l, l.Match)
		}
	}
}
