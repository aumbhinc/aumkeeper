package handlers

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

// ImportProductsHandler is the spreadsheet product import
// (/products/import): upload, preview, then add what is new.
type ImportProductsHandler struct {
	Renderer *render.Renderer
	Service  *services.ProductService
	// Imports keeps uploaded files and adds their products in the
	// background (#627). nil (no database) leaves the one-request import,
	// whose commit also serves previews opened before a deploy.
	Imports *services.ProductImports
	// Ents says whether the business's plan includes reading menus (#1103).
	Ents Entitlements
	// Sent reads menu files the owner sent with their setup answers (#1570),
	// so that they don't have to be uploaded again.
	Sent func(ctx context.Context, workspaceID int, ids []int64) ([][]byte, error)
}

func NewImportProductsHandler(r *render.Renderer, s *services.ProductService) *ImportProductsHandler {
	return &ImportProductsHandler{Renderer: r, Service: s}
}

// importSampleCSV shows the columns and one row per kind of product.
const importSampleCSV = "name,sku,barcode,price,cost,opening stock,family,variant,brand,category,unit,manufacturer,part number,specifications,description\r\n" +
	"House blend coffee 12 oz,COF-012,0123456789012,12.50,7.20,24,House blend,12 oz,Sample Roasters,Coffee,bag,,,Roast: Medium,Whole bean coffee\r\n" +
	"Ceramic mug,MUG-01,,9.00,3.50,12,,,Sample Ceramics,Kitchen,each,,,Color: Blue,Glazed mug\r\n"

// importMenuSampleCSV is the same columns as a short made-up menu, for
// restaurants (#1298). Opening stock is portions, because stock is counted
// for every item until made-to-order lands (#1158). Every row carries the
// brand "Sample Kitchen", as the retail rows carry "Sample Roasters", so a
// sample imported as is stays recognisable as sample data.
const importMenuSampleCSV = "name,sku,barcode,price,cost,opening stock,family,variant,brand,category,unit,manufacturer,part number,specifications,description\r\n" +
	"Chicken curry plate,CURRY-01,,13.50,4.10,30,,,Sample Kitchen,Mains,plate,,,Spice: Medium,Chicken curry with rice\r\n" +
	"Garlic naan,NAAN-01,,3.00,0.60,40,,,Sample Kitchen,Sides,piece,,,,Baked to order\r\n" +
	"Mango lassi 16 oz,LASSI-16,,4.50,1.20,20,,,Sample Kitchen,Drinks,cup,,,,Mango and yogurt\r\n"

// importsMenu reports whether this business picked restaurant at setup, so
// the import offers a sample menu in place of retail products.
func importsMenu(r *http.Request) bool {
	acct, ok := AccountFrom(r.Context())
	return ok && acct.Workspace != nil && acct.Workspace.Industry == services.IndustryRestaurant
}

// WithImports turns on background imports.
func (h *ImportProductsHandler) WithImports(s *services.ProductImports) *ImportProductsHandler {
	h.Imports = s
	return h
}

func (h *ImportProductsHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	// An import sets prices, costs and status, which only owners and
	// administrators may change (as on a product's page, #1285). With no
	// account in the context (local mode) there is nothing to protect.
	if acct, ok := AccountFrom(r.Context()); ok && !acct.CanManageTeam() {
		http.Error(w, "Only an owner or administrator can import products.", http.StatusForbidden)
		return
	}
	switch {
	case r.URL.Path == "/products/import/sample.csv" && (r.Method == http.MethodGet || r.Method == http.MethodHead):
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		if importsMenu(r) {
			w.Header().Set("Content-Disposition", `attachment; filename="aumkeeper-menu-sample.csv"`)
			io.WriteString(w, importMenuSampleCSV)
			break
		}
		w.Header().Set("Content-Disposition", `attachment; filename="aumkeeper-products-sample.csv"`)
		io.WriteString(w, importSampleCSV)
	case r.URL.Path == "/products/import" && r.Method == http.MethodGet:
		if v, ok := importDone(r); ok {
			h.show(w, http.StatusOK, v)
			return
		}
		h.show(w, http.StatusOK, render.ImportProductsView{Stage: "form", Menu: importsMenu(r), Recent: h.recent(r)})
	case r.URL.Path == menuImportPath && r.Method == http.MethodPost && h.Imports.Menus():
		h.readMenu(w, r)
	case h.Imports != nil && r.URL.Path == "/products/import" && r.Method == http.MethodPost:
		h.upload(w, r)
	case h.Imports != nil && importPath.MatchString(r.URL.Path):
		h.file(w, r)
	case r.URL.Path == "/products/import" && r.Method == http.MethodPost:
		h.preview(w, r)
	case r.URL.Path == "/products/import/commit" && r.Method == http.MethodPost:
		h.commit(w, r)
	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
	}
}

func (h *ImportProductsHandler) show(w http.ResponseWriter, status int, v render.ImportProductsView) {
	v.Files = h.Imports != nil
	v.Menus = h.Imports.Menus()
	if h.Renderer == nil {
		http.Error(w, "Import is unavailable right now.", http.StatusServiceUnavailable)
		return
	}
	h.Renderer.RenderStatus(w, status, "importproducts", &render.RenderData{
		Title: "Import products • AumKeeper", Page: "importproducts", ImportProducts: v,
	})
}

// readUpload reads the chosen CSV file, refusing anything over the limit.
func readUpload(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	r.Body = http.MaxBytesReader(w, r.Body, services.MaxImportBytes+64<<10)
	if err := r.ParseMultipartForm(services.MaxImportBytes); err != nil {
		return nil, err
	}
	f, _, err := r.FormFile("file")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, services.MaxImportBytes+1))
}

func (h *ImportProductsHandler) preview(w http.ResponseWriter, r *http.Request) {
	if h.Service == nil {
		http.Error(w, "Import is unavailable right now.", http.StatusServiceUnavailable)
		return
	}
	data, err := readUpload(w, r)
	if err != nil {
		h.show(w, http.StatusBadRequest, render.ImportProductsView{Stage: "form", Problem: "Choose a CSV file to preview."})
		return
	}
	plan, err := h.Service.PlanImport(r.Context(), workspaceID(r), data)
	if err != nil {
		h.failFile(w, err)
		return
	}
	h.show(w, http.StatusOK, previewView(plan, string(data)))
}

func (h *ImportProductsHandler) commit(w http.ResponseWriter, r *http.Request) {
	if h.Service == nil {
		http.Error(w, "Import is unavailable right now.", http.StatusServiceUnavailable)
		return
	}
	// The preview form posts the file back as multipart, which sends it as
	// it is: URL encoding grew a CSV up to three times, so a file that
	// previewed failed here (#1285). URL-encoded posts still work.
	r.Body = http.MaxBytesReader(w, r.Body, services.MaxImportBytes+64<<10)
	var err error
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		err = r.ParseMultipartForm(services.MaxImportBytes + 64<<10)
	} else {
		err = r.ParseForm()
	}
	if err != nil {
		h.show(w, http.StatusBadRequest, render.ImportProductsView{Stage: "form", Problem: "The import was too large. Preview the file again."})
		return
	}
	data := []byte(r.PostFormValue("csv"))
	// The key is absent from a preview opened before #1356: no repeat check.
	key := onceKey(r.PostFormValue("requestKey"), string(data))
	res, err := h.Service.CommitImportOnce(r.Context(), workspaceID(r), data, actor(r), key)
	if err != nil {
		h.failFile(w, err)
		return
	}
	// Redirect to the result, so that reloading it sends nothing again.
	http.Redirect(w, r, fmt.Sprintf("/products/import?added=%d&skipped=%d&failed=%d", res.Created, res.Skipped, res.Failed), http.StatusSeeOther)
}

// importDone reads the result a commit redirected to. ok is false when the
// address has no such counts, or ones that no import could produce.
func importDone(r *http.Request) (v render.ImportProductsView, ok bool) {
	v.Stage = "done"
	for name, n := range map[string]*int{"added": &v.Created, "skipped": &v.Skipped, "failed": &v.Failed} {
		var err error
		if *n, err = strconv.Atoi(r.URL.Query().Get(name)); err != nil || *n < 0 || *n > services.MaxImportRows {
			return render.ImportProductsView{}, false
		}
	}
	return v, true
}

// failFile shows a file-level problem on the upload form.
func (h *ImportProductsHandler) failFile(w http.ResponseWriter, err error) {
	msg := "The file could not be imported. Check it and try again."
	if errors.Is(err, services.ErrImportFile) {
		msg = err.Error()
	}
	h.show(w, http.StatusBadRequest, render.ImportProductsView{Stage: "form", Problem: msg})
}

func previewView(plan services.ImportPreview, csv string) render.ImportProductsView {
	v := render.ImportProductsView{
		Stage: "preview", Create: plan.Create, Skip: plan.Skip, Errors: plan.Errors, CSV: csv, RequestKey: newFormToken(),
		Source: plan.Source, Ignored: plan.Ignored, Notes: plan.Notes,
	}
	for _, row := range plan.Rows {
		label := map[string]string{
			services.ImportCreate: "Will add",
			services.ImportSkip:   "Skipped",
			services.ImportError:  "Fix this row",
		}[row.Outcome]
		v.Rows = append(v.Rows, render.ImportProductsRow{
			Line: row.Line, Name: row.Name, SKU: row.SKU, Label: label, Reason: row.Reason,
		})
	}
	return v
}
