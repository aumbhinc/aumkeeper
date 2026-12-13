package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// Browser titles name the page's real action and use the shared
// "<Page> · AumKeeper" format, on create and edit alike (#399).
func TestCustomerTitlesMatchAction(t *testing.T) {
	h := handlers.NewCustomersHandler(render.NewRenderer(loadTemplates(t), false), nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/addcustomer", nil))
	if !strings.Contains(rec.Body.String(), "<title>Add Customer · AumKeeper</title>") {
		t.Errorf("add customer title is wrong")
	}
}

func TestEditCustomerTitleMatchesAction(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_page_titles")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	svc := services.NewCustomerService(repository.NewCustomerRepository(repository.New(pool)))
	h := handlers.NewCustomersHandler(render.NewRenderer(loadTemplates(t), false), svc)
	owner := newAccount(t, ctx, pool, "titles-owner@example.com")
	owner.Role = domain.RoleOwner
	c, err := svc.CreateCustomer(ctx, domain.Customer{WorkspaceID: owner.Workspace.ID, FirstName: "Ann", LastName: "Lee", Status: domain.CustomerActive})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	asAccount(owner, h).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/customers/"+strconv.Itoa(c.ID)+"/edit", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "<title>Edit Customer · AumKeeper</title>") {
		t.Errorf("edit customer title is wrong (status %d)", rec.Code)
	}
}
