package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/csv"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// A Nepal business's exports and PDFs say NPR, taken from its own workspace
// (#1336); a US business's say USD.
func TestExportsAndPDFCarryTheBusinessCurrency(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_export_currency")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	repos := repository.New(pool)
	customers := services.NewCustomerService(repository.NewCustomerRepository(repos))
	products := services.NewProductService(repository.NewProductRepository(repos))
	orders := services.NewOrderService(repository.NewOrderRepository(repos), nil)
	invoices := services.NewInvoiceService(repository.NewInvoiceRepository(repos), nil)

	// A header naming money means the file must say which currency it is.
	money := regexp.MustCompile(`price|cost|cents|amount|total|wage|gross`)

	for i, tc := range []struct{ country, code, box string }{
		{"NP", "NPR", "[0 0 595.28 841.89]"},
		{"US", "USD", "[0 0 612.00 792.00]"},
	} {
		acct := newAccount(t, ctx, pool, fmt.Sprintf("owner%d@example.com", i))
		acct.Role = domain.RoleOwner
		ws := acct.Workspace.ID
		// Before any amount exists, as the database requires.
		if _, err := pool.Exec(ctx, `UPDATE workspaces SET country = $2, currency = $3 WHERE id = $1`, ws, tc.country, tc.code); err != nil {
			t.Fatal(err)
		}
		acct.Workspace.Country, acct.Workspace.Currency = tc.country, tc.code

		c, err := customers.CreateCustomer(ctx, domain.Customer{WorkspaceID: ws, FirstName: "Asha", LastName: "Shrestha"})
		if err != nil {
			t.Fatal(err)
		}
		p, err := products.CreateProduct(ctx, domain.Product{WorkspaceID: ws, SKU: "RICE", Name: "Rice", Price: 123456.5, StockQuantity: 10})
		if err != nil {
			t.Fatal(err)
		}
		o, err := orders.CreateOrder(ctx, domain.Order{WorkspaceID: ws, CustomerID: c.ID, Items: []domain.OrderItem{{ProductID: p.ID, Quantity: 1}}})
		if err != nil {
			t.Fatal(err)
		}
		inv, err := invoices.CreateInvoice(ctx, ws, o.ID)
		if err != nil {
			t.Fatal(err)
		}
		get := func(h http.Handler, path string) []byte {
			t.Helper()
			rec := httptest.NewRecorder()
			asAccount(acct, h).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("%s: %d %s", path, rec.Code, rec.Body.String())
			}
			return rec.Body.Bytes()
		}

		// The invoice PDF reads the currency and paper from the workspace.
		pdf := get(handlers.NewInvoicesHandler(nil, invoices), fmt.Sprintf("/invoices/%d.pdf", inv.ID))
		if !bytes.Contains(pdf, []byte("/MediaBox "+tc.box)) {
			t.Errorf("%s invoice PDF is on the wrong paper", tc.code)
		}

		dataHandler := handlers.NewDataHandler(render.NewRenderer(loadTemplates(t), false), repository.NewWorkspaceDataStore(repos), nil)
		archive := get(dataHandler, "/data/export.zip")
		priced := 0
		for name, content := range exportFiles(t, archive) {
			if name == "README.txt" {
				want := "Money is in dollars"
				if tc.code != "USD" {
					want = "Money is in NPR"
				}
				if !strings.Contains(content, want) {
					t.Errorf("%s README: %s", tc.code, content)
				}
				continue
			}
			rows, err := csv.NewReader(strings.NewReader(content)).ReadAll()
			if err != nil {
				t.Fatal(err)
			}
			last := len(rows[0]) - 1
			hasCurrency := rows[0][last] == "currency"
			// price_level names a tier, total_rows counts an import's rows and
			// cost_code is a ledger account's code (#1540): none is an amount.
			if money.MatchString(strings.NewReplacer("price_level", "", "total_rows", "", "cost_code", "").Replace(strings.Join(rows[0], ","))) && !hasCurrency {
				t.Errorf("%s has money columns but no currency column: %v", name, rows[0])
			}
			if !hasCurrency {
				continue
			}
			priced++
			want := tc.code
			if name == "subscription.csv" || name == "plan_orders.csv" {
				want = "USD" // AumKeeper's own prices
			}
			for _, row := range rows[1:] {
				if row[last] != want {
					t.Errorf("%s %s: currency %q, want %q", tc.code, name, row[last], want)
				}
			}
		}
		// A business that never used included tax has no columns for it.
		files := exportFiles(t, archive)
		for _, name := range []string{"orders.csv", "invoices.csv"} {
			if head, _, _ := strings.Cut(files[name], "\n"); !strings.HasSuffix(head, ",created_at,currency") {
				t.Errorf("%s %s header: %s", tc.code, name, head)
			}
		}
		if priced < 10 {
			t.Errorf("%s: only %d files carry a currency", tc.code, priced)
		}

		for _, kind := range []string{"sales", "payments"} {
			for _, names := range []string{"", "&names=1"} {
				body := get(handlers.NewAccountantExportHandler(pool),
					"/executive/export.csv?from=2026-01-01&to=2026-12-31&kind="+kind+names)
				r := csv.NewReader(bytes.NewReader(body))
				r.FieldsPerRecord = -1
				rows, err := r.ReadAll()
				if err != nil {
					t.Fatal(err)
				}
				last := len(rows[0]) - 1
				if rows[0][last] != "Currency" {
					t.Fatalf("%s %s header: %v", tc.code, kind, rows[0])
				}
				for _, row := range rows[1:] {
					if len(row) != len(rows[0]) || row[last] != tc.code {
						t.Errorf("%s %s row: %q", tc.code, kind, row)
					}
				}
			}
		}
	}
}

func exportFiles(t *testing.T, data []byte) map[string]string {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(rc)
		rc.Close()
		if err != nil {
			t.Fatal(err)
		}
		files[f.Name] = string(b)
	}
	return files
}
