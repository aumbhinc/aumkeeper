package main

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"mime/multipart"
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

// A customer's photo is uploaded, shown on the edit page, served back as a
// JPEG to people in the same workspace, and never to anyone else.
func TestCustomerPhotoRoundTrip(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_customer_photos")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}

	svc := services.NewCustomerService(repository.NewCustomerRepository(repository.New(pool)))
	h := handlers.NewCustomersHandler(render.NewRenderer(loadTemplates(t), false), svc)
	ownerAcct := newAccount(t, ctx, pool, "photo-owner@example.com")
	ownerAcct.Role = "owner"
	owner := asAccount(ownerAcct, h)
	other := asAccount(newAccount(t, ctx, pool, "photo-other@example.com"), h)

	c, err := svc.CreateCustomer(ctx, domain.Customer{WorkspaceID: ownerAcct.Workspace.ID, FirstName: "Ann", LastName: "Lee", Status: domain.CustomerActive})
	if err != nil {
		t.Fatal(err)
	}

	var pngBuf bytes.Buffer
	if err := png.Encode(&pngBuf, image.NewRGBA(image.Rect(0, 0, 800, 600))); err != nil {
		t.Fatal(err)
	}
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, _ := mw.CreateFormFile("image", "ann.png")
	fw.Write(pngBuf.Bytes())
	mw.Close()

	upload := httptest.NewRequest(http.MethodPost, "/customers/"+strconv.Itoa(c.ID)+"/photo", &body)
	upload.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	owner.ServeHTTP(rec, upload)
	if rec.Code != http.StatusSeeOther || !strings.Contains(rec.Header().Get("Location"), "photo=1") {
		t.Fatalf("upload: status %d, location %q", rec.Code, rec.Header().Get("Location"))
	}

	rec = httptest.NewRecorder()
	owner.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/customers/"+strconv.Itoa(c.ID)+"/photo", nil))
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "image/jpeg" {
		t.Fatalf("photo: status %d, type %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if _, _, err := image.DecodeConfig(rec.Body); err != nil {
		t.Fatalf("served photo is not an image: %v", err)
	}

	rec = httptest.NewRecorder()
	owner.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/customers/"+strconv.Itoa(c.ID)+"/edit", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "/customers/"+strconv.Itoa(c.ID)+"/photo?v=") {
		t.Fatalf("edit page does not show the photo")
	}

	rec = httptest.NewRecorder()
	owner.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/customers", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "/customers/"+strconv.Itoa(c.ID)+"/photo?v=") {
		t.Fatalf("customer list does not show the photo (status %d)", rec.Code)
	}

	rec = httptest.NewRecorder()
	other.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/customers/"+strconv.Itoa(c.ID)+"/photo", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("another workspace saw the photo: %d", rec.Code)
	}
}
