package main

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

// TestOnboardingJourney covers the zero-friction journey (#1205): after the
// business name, the owner adds one product with a photo and no price,
// lands on the Go Online card, taps it once, and the public website shows
// that product with its photo. No address or hours are asked for first.
func TestOnboardingJourney(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	t.Setenv("BASE_URL", "https://aumkeeper.test")
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_onboarding_journey")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	owner := newAccount(t, ctx, pool, "journey-glass@example.test")
	owner.Role = domain.RoleOwner
	if _, err := pool.Exec(ctx, `UPDATE workspaces SET name='Journey Glass' WHERE id=$1`, owner.Workspace.ID); err != nil {
		t.Fatal(err)
	}
	owner.Workspace.Name = "Journey Glass"
	products := services.NewProductService(repository.NewProductRepository(repository.New(pool)))
	first := handlers.NewFirstProductHandler(products)
	settings := handlers.NewMerchantStoreHandler(pool, "", true)
	public := secureHandler(buildRoutes(render.NewRenderer(loadTemplates(t), false), pool), false)

	// Step 2: the photo step names the business and needs no address.
	rec := httptest.NewRecorder()
	asAccount(owner, first).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, handlers.FirstProductPath, nil))
	if page := rec.Body.String(); rec.Code != http.StatusOK || !strings.Contains(page, "Journey Glass") || !strings.Contains(page, `capture="environment"`) || strings.Contains(page, "Where and when are you open") {
		t.Fatalf("first product step: %d", rec.Code)
	}

	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	file, err := form.CreateFormFile("image", "photo.png")
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(file, image.NewRGBA(image.Rect(0, 0, 8, 8))); err != nil {
		t.Fatal(err)
	}
	_ = form.WriteField("name", "Glass repair")
	_ = form.WriteField("price", "")
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, handlers.FirstProductPath, &body)
	req.Header.Set("Content-Type", form.FormDataContentType())
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec = httptest.NewRecorder()
	asAccount(owner, first).ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/online-store?first=1#go-online" {
		t.Fatalf("first product: %d %q %s", rec.Code, rec.Header().Get("Location"), rec.Body.String())
	}
	var id int
	var hasPhoto bool
	if err := pool.QueryRow(ctx, `SELECT p.id, EXISTS (SELECT 1 FROM product_images i WHERE i.product_id=p.id)
		FROM products p WHERE p.workspace_id=$1 AND p.name='Glass repair' AND p.status='active'`, owner.Workspace.ID).Scan(&id, &hasPhoto); err != nil || !hasPhoto {
		t.Fatalf("first product saved without its photo: %v", err)
	}

	// A cross-site post saves nothing.
	cross := httptest.NewRequest(http.MethodPost, handlers.FirstProductPath, strings.NewReader("name=Other"))
	cross.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	cross.Header.Set("Sec-Fetch-Site", "cross-site")
	cross.Header.Set("Origin", "https://evil.test")
	rec = httptest.NewRecorder()
	asAccount(owner, first).ServeHTTP(rec, cross)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-site first product: %d", rec.Code)
	}

	// Step 3: one tap on Go Online.
	goReq := httptest.NewRequest(http.MethodPost, "/online-store", strings.NewReader(url.Values{"action": {"go-online"}}.Encode()))
	goReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	goReq.Header.Set("Sec-Fetch-Site", "same-origin")
	rec = httptest.NewRecorder()
	asAccount(owner, settings).ServeHTTP(rec, goReq)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("go online: %d", rec.Code)
	}

	// Step 4: the website is public, with the product and its photo.
	pub := httptest.NewRecorder()
	get := httptest.NewRequest(http.MethodGet, "/shop/journey-glass", nil)
	get.Host = "aumkeeper.test"
	public.ServeHTTP(pub, get)
	if page := pub.Body.String(); pub.Code != http.StatusOK || !strings.Contains(page, "Glass repair") || !strings.Contains(page, "/shop/journey-glass/photo/") {
		t.Fatalf("public website after onboarding: %d", pub.Code)
	}
}
