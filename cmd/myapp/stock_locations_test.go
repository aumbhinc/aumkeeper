package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

func TestLocationTransfers(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dsn, "e2e_locations")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "locations@example.com")
	owner.Role = domain.RoleOwner
	other := newAccount(t, ctx, pool, "other-locations@example.com")
	ws := owner.Workspace.ID
	repo := repository.NewProductRepository(repository.New(pool))
	svc := services.NewProductService(repo)
	product, err := svc.CreateProductAs(ctx, domain.Product{WorkspaceID: ws, Name: "Mug", SKU: "CUP", StockQuantity: 20}, owner.User)
	if err != nil {
		t.Fatal(err)
	}
	id := product.ID
	h := handlers.NewProductsHandler(render.NewRenderer(loadTemplates(t), false), svc)
	h.Locations = pool
	path := "/products/" + itoa(id)
	send := func(acct domain.Account, form url.Values) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if form != nil {
			req = httptest.NewRequest(http.MethodPost, path+"/transfer", strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		rec := httptest.NewRecorder()
		asAccount(acct, h).ServeHTTP(rec, req)
		return rec
	}
	read := func(want ...int) []domain.StockLocation {
		t.Helper()
		product, err = repo.Get(ctx, ws, id)
		if err != nil {
			t.Fatal(err)
		}
		bins, err := repository.LocationBalances(ctx, pool, product)
		if err != nil || len(bins) != len(want) {
			t.Fatalf("balances: %+v %v", bins, err)
		}
		sum := 0
		for i, n := range want {
			if bins[i].Quantity != n {
				t.Fatalf("got %+v want %v", bins, want)
			}
			sum += n
		}
		if product.StockQuantity != sum {
			t.Fatal("total mismatch")
		}
		return bins
	}
	read(20)
	form := url.Values{"version": {product.UpdatedAt.Format(time.RFC3339Nano)}, "from": {"0"}, "to": {"-1"}, "newLocation": {"Back room"}, "units": {"12"}}
	member := owner
	member.Role = domain.RoleMember
	if r := send(member, form); r.Code != 403 {
		t.Fatalf("member: %d", r.Code)
	}
	if r := send(owner, form); r.Code != 303 {
		t.Fatalf("transfer: %d %s", r.Code, r.Body.String())
	}
	if r := send(owner, form); r.Code != 409 {
		t.Fatalf("retry: %d", r.Code)
	}
	if r := send(owner, nil); r.Code != 200 || !strings.Contains(r.Body.String(), "Back room") || !strings.Contains(r.Body.String(), "Transferred 12") {
		t.Fatalf("missing transfer: %d", r.Code)
	}
	bins := read(8, 12)
	move := func(from, to int64, name string, n int) error {
		return repository.TransferStock(ctx, pool, ws, id, repository.Transfer{From: from, To: to, NewLocation: name, Quantity: n, Version: product.UpdatedAt}, owner.User)
	}
	if err := move(0, 0, "Overflow", 9); !errors.Is(err, repository.ErrTransfer) {
		t.Fatalf("overdraw: %v", err)
	}
	read(8, 12)
	var foreign int64
	if err := pool.QueryRow(ctx, "INSERT INTO stock_locations(workspace_id,name) VALUES($1,'Outside') RETURNING id", other.Workspace.ID).Scan(&foreign); err != nil {
		t.Fatal(err)
	}
	if err := move(0, foreign, "", 1); !errors.Is(err, repository.ErrTransfer) {
		t.Fatalf("foreign location: %v", err)
	}
	if err := move(bins[1].ID, 0, "Shelf B", 5); err != nil {
		t.Fatal(err)
	}
	bins = read(8, 7, 5)
	if err := move(bins[2].ID, bins[1].ID, "", 1); err != nil {
		t.Fatal(err)
	}
	read(8, 8, 4)
	if _, err := repo.AdjustStock(ctx, ws, id, -18, nil, domain.StockDamaged, "", owner.User); err != nil {
		t.Fatal(err)
	}
	read(0, 0, 2)
	if _, err := repo.AdjustStock(ctx, ws, id, 6, nil, domain.StockReceived, "", owner.User); err != nil {
		t.Fatal(err)
	}
	read(6, 0, 2)
	done := make(chan error, 2)
	for range 2 {
		go func() { done <- move(0, bins[1].ID, "", 4) }()
	}
	first, second := <-done, <-done
	if first != nil {
		first, second = second, first
	}
	if first != nil || !errors.Is(second, repository.ErrEditConflict) {
		t.Fatalf("concurrent transfer: %v / %v", first, second)
	}
	read(2, 4, 2)
}
