package handlers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"aumkeeper/internal/render"
)

func TestImportSampleCSV(t *testing.T) {
	h := NewImportProductsHandler(featureRenderer(t), nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/products/import/sample.csv", nil))
	if rec.Code != http.StatusOK || !strings.HasPrefix(rec.Header().Get("Content-Type"), "text/csv") {
		t.Fatalf("status %d, type %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if !strings.HasPrefix(rec.Body.String(), "name,sku,barcode,price,cost,opening stock") {
		t.Fatalf("sample header: %q", rec.Body.String())
	}
}

func TestImportFormAndMissingService(t *testing.T) {
	h := NewImportProductsHandler(featureRenderer(t), nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/products/import", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `type="file"`) {
		t.Fatalf("form: status %d", rec.Code)
	}
	// Without a catalog service, previewing and committing are refused, not crashed.
	for _, path := range []string{"/products/import", "/products/import/commit"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, strings.NewReader("")))
		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("%s without a service: status %d", path, rec.Code)
		}
	}
}

func TestImportPreviewStageRendersTheCommitForm(t *testing.T) {
	v := render.ImportProductsView{
		Stage: "preview", Create: 1, Skip: 1, Errors: 1,
		CSV: "name,sku\r\nMug,\"MUG-01\"\r\n",
		Rows: []render.ImportProductsRow{
			{Line: 2, Name: "Mug", SKU: "MUG-01", Label: "Will add"},
			{Line: 3, Name: "Tea", SKU: "TEA-1", Label: "Skipped", Reason: "SKU is already used by Tea"},
			{Line: 4, Name: "", Label: "Fix this row", Reason: "Enter the product's name."},
		},
	}
	rec := httptest.NewRecorder()
	featureRenderer(t).OK(rec, "importproducts", &render.RenderData{ImportProducts: v})
	body := rec.Body.String()
	for _, want := range []string{"1 to add", "Will add", "Fix this row", `action="/products/import/commit"`, `name="csv"`, "Add 1 product"} {
		if !strings.Contains(body, want) {
			t.Errorf("preview missing %q", want)
		}
	}
	if strings.Contains(body, `"MUG-01"`) {
		t.Error("the CSV must be attribute-escaped in the hidden field")
	}
}

func TestImportPreviewWithNoProductsDisablesAdd(t *testing.T) {
	rec := httptest.NewRecorder()
	featureRenderer(t).OK(rec, "importproducts", &render.RenderData{ImportProducts: render.ImportProductsView{Stage: "preview", Errors: 2, CSV: "name\nX\n"}})
	if !strings.Contains(rec.Body.String(), "disabled") {
		t.Error("the add button should be disabled when nothing can be added")
	}
}

func TestImportDoneStageReportsCounts(t *testing.T) {
	rec := httptest.NewRecorder()
	featureRenderer(t).OK(rec, "importproducts", &render.RenderData{ImportProducts: render.ImportProductsView{Stage: "done", Created: 3, Skipped: 1, Failed: 2}})
	if !strings.Contains(rec.Body.String(), "3 added") || !strings.Contains(rec.Body.String(), "2 failed") {
		t.Fatalf("result counts missing: %s", rec.Body.String())
	}
}
