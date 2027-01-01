package handlers

import (
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/export"
	"aumkeeper/internal/render"
)

// listDownloads is where one list is downloaded: /data/lists/customers.csv.
const listDownloads = "/data/lists/"

// businessLists are the lists on Import my business (/data/import), in the
// order that works: orders need their products and customers first. Name is
// the list's file in the export. A list without Import can only be filled in
// one record at a time, at Page; give it Import when its importer is live.
var businessLists = []render.BusinessList{
	{Name: "products", Title: "Products", Page: "/products", Import: "/products/import",
		Help: "Prices, costs, stock and barcodes. An Excel or CSV file with up to 10,000 products, or an export from Shopify or Square."},
	{Name: "customers", Title: "Customers", Page: "/customers", Import: "/customers/import",
		Help: "A name is enough. Nobody is contacted."},
	{Name: "staff", Title: "Staff", Page: "/staffs", Import: "/staffs/import",
		Help: "A name is enough. No invitations are sent."},
	{Name: "tasks", Title: "Tasks", Page: "/tasks", Import: "/tasks/import",
		Help: "What to do, and if you like who does it, when, and how often it repeats. Add staff first."},
	{Name: "orders", Title: "New orders", Page: "/orders", Import: "/orders/import",
		Help: "Orders still to be filled. They take items out of stock, so add products and customers first."},
	{Name: "stock_counts", Title: "Stock counts", Page: "/products/counts", Import: countFilePath,
		Help: "What you counted, from a spreadsheet, for up to 10,000 products. You check it before stock changes."},
	{Name: "suppliers", Title: "Suppliers", Page: "/purchasing", Import: "/purchasing/import", Help: "A name is enough."},
	{Name: "shifts", Title: "Shifts", Page: "/schedule", Import: "/schedule/import",
		Help: "Added as drafts. Your team sees them after you publish the week. Add staff first."},
	{Name: "income_and_expenses", Title: "Expenses", Page: "/ledger", Import: "/ledger/import",
		Help: "Money you already spent. The download has your income too."},
}

// importPage shows every list with how much is in it, how to add many at
// once, and a download.
func (h *DataHandler) importPage(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	if !acct.CanManageTeam() {
		http.Error(w, "Only an owner or administrator can import records.", http.StatusForbidden)
		return
	}
	data := &render.RenderData{Title: "Import my business", Description: "Bring in your lists, or download them", Page: "data",
		Account: accountBar(acct)}
	v := &data.BusinessImport
	var counts map[string]int
	if h.Data != nil {
		var err error
		if counts, err = h.Data.ListCounts(r.Context(), acct.Workspace.ID); err != nil {
			// The page still leads to every list; it only can't say how many.
			log.Printf("❌ import page: workspace %d: %v", acct.Workspace.ID, err)
		}
	}
	for _, l := range businessLists {
		l.Count, l.Counted = counts[l.Name], counts != nil
		if l.Import != "" {
			v.Ready = append(v.Ready, l)
		} else {
			v.OneByOne = append(v.OneByOne, l)
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	h.Renderer.RenderStatus(w, http.StatusOK, "data_import", data)
}

// exportList sends one of businessLists as a CSV file.
func (h *DataHandler) exportList(w http.ResponseWriter, r *http.Request, acct domain.Account) {
	name, isCSV := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, listDownloads), ".csv")
	known := false
	for _, l := range businessLists {
		known = known || l.Name == name
	}
	if !isCSV || !known {
		http.NotFound(w, r)
		return
	}
	h.download(w, r, acct, strings.ReplaceAll(name, "_", " "), "csv", func(out io.Writer, access export.Access, _ time.Time) error {
		lw := export.NewListWriter(out)
		if err := h.Data.ExportList(r.Context(), acct.Workspace.ID, name, access, lw); err != nil {
			return err
		}
		return lw.Close()
	})
}
