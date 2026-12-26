package services

import (
	"context"
	"errors"
	"strings"
	"testing"

	"aumkeeper/internal/domain"
)

const importHeader = "name,sku,barcode,price,cost,opening stock\n"

func importPlan(t *testing.T, repo *fakeProductRepo, ws int, csv string) ImportPreview {
	t.Helper()
	plan, err := NewProductService(repo).PlanImport(context.Background(), ws, []byte(importHeader+csv))
	if err != nil {
		t.Fatalf("PlanImport: %v", err)
	}
	return plan
}

func outcomes(plan ImportPreview) []string {
	var out []string
	for _, r := range plan.Rows {
		out = append(out, r.Outcome)
	}
	return out
}

func TestParseImportFileNeedsAName(t *testing.T) {
	if _, _, err := ParseImportFile([]byte("sku,price\nA1,2\n")); !errors.Is(err, ErrImportFile) {
		t.Fatalf("missing name column: %v", err)
	}
	if _, _, err := ParseImportFile([]byte("")); !errors.Is(err, ErrImportFile) {
		t.Fatalf("empty file: %v", err)
	}
	// Headers are matched without case, and aliases are accepted.
	if _, cols, err := ParseImportFile([]byte("Product Name,SKU,Opening Stock\nMug,M1,4\n")); err != nil || cols["name"] != 0 || cols["stock"] != 2 {
		t.Fatalf("aliases: %v %v", cols, err)
	}
}

func TestParseImportFileRowLimit(t *testing.T) {
	var b strings.Builder
	b.WriteString("name\n")
	for i := 0; i <= MaxImportRows; i++ {
		b.WriteString("Item\n")
	}
	if _, _, err := ParseImportFile([]byte(b.String())); !errors.Is(err, ErrImportFile) {
		t.Fatalf("expected the row limit to refuse the file: %v", err)
	}
}

func TestPlanImportClassifiesRows(t *testing.T) {
	repo := &fakeProductRepo{created: []domain.Product{
		{ID: 1, WorkspaceID: 1, Name: "House coffee", SKU: "COF-012", Barcodes: []string{"999"}},
	}}
	plan := importPlan(t, repo, 1, strings.Join([]string{
		"Ceramic mug,MUG-01,,9.00,3.50,12",      // create
		"House coffee 2,COF-012,,12.50,7.20,24", // sku taken by an existing product
		"Tea,TEA-1,999,4,2,0",                   // barcode taken by an existing product
		",NONAME,,5,1,0",                        // no name
		"Jam,JAM-1,,abc,1,0",                    // bad price
		"Honey,HON-1,,6,2,-3",                   // negative stock
		"Mug again,MUG-01,,9.00,3.50,1",         // repeats an earlier row
		"Expensive,EXP-1,,\"$1,250.00\",900,2",  // amounts with $ and commas
	}, "\n"))
	want := []string{ImportCreate, ImportSkip, ImportSkip, ImportError, ImportError, ImportError, ImportSkip, ImportCreate}
	got := outcomes(plan)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("outcomes = %v, want %v (reasons: %+v)", got, want, plan.Rows)
	}
	if plan.Create != 2 || plan.Skip != 3 || plan.Errors != 3 {
		t.Fatalf("counts create=%d skip=%d errors=%d", plan.Create, plan.Skip, plan.Errors)
	}
	if !strings.Contains(plan.Rows[1].Reason, "House coffee") || !strings.Contains(plan.Rows[6].Reason, "earlier row") {
		t.Fatalf("reasons not explained: %+v", plan.Rows)
	}
}

func TestPlanImportIsScopedToTheWorkspace(t *testing.T) {
	repo := &fakeProductRepo{created: []domain.Product{{ID: 1, WorkspaceID: 1, Name: "Mug", SKU: "MUG-01"}}}
	plan := importPlan(t, repo, 2, "Mug,MUG-01,,9,3,1\n")
	if plan.Create != 1 {
		t.Fatalf("another workspace's SKU must not block the import: %+v", plan.Rows)
	}
}

func TestCommitImportRetriesWithoutDuplicates(t *testing.T) {
	repo := &fakeProductRepo{}
	src := []byte(importHeader + "Mug,MUG-01,,9,3,1\nBowl,BOWL-1,,7,2,4\nBad,BAD-1,,x,1,0\n")
	svc := NewProductService(repo)
	first, err := svc.CommitImport(context.Background(), 1, src, domain.User{})
	if err != nil {
		t.Fatal(err)
	}
	if first != (ImportResult{Created: 2, Skipped: 0, Failed: 1}) {
		t.Fatalf("first commit = %+v", first)
	}
	// The same file again, as after a double submit or a dropped connection.
	second, err := svc.CommitImport(context.Background(), 1, src, domain.User{})
	if err != nil {
		t.Fatal(err)
	}
	if second != (ImportResult{Created: 0, Skipped: 2, Failed: 1}) {
		t.Fatalf("retry must skip what exists, got %+v", second)
	}
	if len(repo.created) != 2 {
		t.Fatalf("retry created duplicates: %d products", len(repo.created))
	}
}

func TestCommitImportCountsSaveFailures(t *testing.T) {
	repo := &fakeProductRepo{err: errors.New("database unavailable")}
	res, err := NewProductService(repo).CommitImport(context.Background(), 1,
		[]byte(importHeader+"Mug,MUG-01,,9,3,1\nBowl,BOWL-1,,7,2,4\n"), domain.User{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Created != 0 || res.Failed != 2 {
		t.Fatalf("partial failure counts = %+v", res)
	}
}

func TestImportVariants(t *testing.T) {
	repo := &fakeProductRepo{created: []domain.Product{{WorkspaceID: 1, Name: "Tea", ProductMaster: domain.ProductMaster{Family: "Tea", Variant: "Green"}}}}
	plan, err := NewProductService(repo).PlanImport(context.Background(), 1, []byte("name,family,variant,specifications\nTea,Tea,Green,\nTea,Tea,White,Weight: 50 g\nTea,tea,WHITE,\nTea,Tea,,\nCup,,,invalid\n"))
	if err != nil || plan.Create != 1 || plan.Skip != 2 || plan.Errors != 2 || plan.Rows[1].product.Attributes["Weight"] != "50 g" {
		t.Fatalf("%+v %v", plan, err)
	}
}

// An import cut off part way is finished by sending the same form again,
// which reports the whole import; another key is another import (#1356).
func TestCommitImportOnceFinishesACutOffImport(t *testing.T) {
	repo := &fakeProductRepo{created: []domain.Product{{ID: 1, WorkspaceID: 1, Name: "Mug", SKU: "SKU-9", RequestKey: "form-0"}}}
	svc := NewProductService(repo)
	src := []byte(importHeader + "Mug,,,9,3,1\nBowl,,,7,2,4\n")
	for range 2 {
		res, err := svc.CommitImportOnce(context.Background(), 1, src, domain.User{}, "form")
		if err != nil || res != (ImportResult{Created: 2}) || len(repo.created) != 2 {
			t.Fatalf("same form: %+v, %v, %d products", res, err, len(repo.created))
		}
	}
	if res, err := svc.CommitImportOnce(context.Background(), 1, src, domain.User{}, "next"); err != nil || res.Created != 2 || len(repo.created) != 4 {
		t.Fatalf("another form: %+v, %v, %d products", res, err, len(repo.created))
	}
}
