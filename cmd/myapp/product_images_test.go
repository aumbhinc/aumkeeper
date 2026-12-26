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
	"strings"
	"testing"

	"aumkeeper/api/handlers"
	"aumkeeper/db"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"
)

func pngBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, w, h))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// multipartBody builds a form with fields and, if file is not nil, an
// "image" file.
func multipartBody(t *testing.T, fields map[string]string, file []byte) (*bytes.Buffer, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		mw.WriteField(k, v)
	}
	if file != nil {
		fw, err := mw.CreateFormFile("image", "photo.png")
		if err != nil {
			t.Fatal(err)
		}
		fw.Write(file)
	}
	mw.Close()
	return &buf, mw.FormDataContentType()
}

func TestProductImagesFlow(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_product_images")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}

	svc := services.NewProductService(repository.NewProductRepository(repository.New(pool)))
	rd := render.NewRenderer(loadTemplates(t), false)
	list := handlers.NewProductsHandler(rd, svc)
	add := handlers.NewAddProductHandler(rd, svc)
	owner := newAccount(t, ctx, pool, "owner@example.com")
	other := newAccount(t, ctx, pool, "other@example.com")

	send := func(acct domain.Account, h http.Handler, method, target string, body *bytes.Buffer, ctype string) *httptest.ResponseRecorder {
		t.Helper()
		var req *http.Request
		if body != nil {
			req = httptest.NewRequest(method, target, body)
			req.Header.Set("Content-Type", ctype)
		} else {
			req = httptest.NewRequest(method, target, nil)
		}
		rec := httptest.NewRecorder()
		asAccount(acct, h).ServeHTTP(rec, req)
		return rec
	}
	fields := map[string]string{"name": "Oat Latte", "sku": "LAT-OAT", "price": "4.50", "stockQuantity": "10", "unit": "each", "status": "active"}

	// A non-picture is refused and nothing is saved.
	body, ct := multipartBody(t, fields, []byte("<svg><script>alert(1)</script></svg>"))
	rec := send(owner, add, http.MethodPost, "/addproduct", body, ct)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), "JPEG, PNG, GIF or WebP") {
		t.Fatalf("bad picture: want 422 with a message, got %d", rec.Code)
	}
	if ps, _ := svc.ListProducts(ctx, owner.Workspace.ID); len(ps) != 0 {
		t.Fatal("product saved despite a bad picture")
	}

	// Add with a picture.
	pic := pngBytes(t, 40, 30)
	body, ct = multipartBody(t, fields, pic)
	rec = send(owner, add, http.MethodPost, "/addproduct", body, ct)
	added := rec.Header().Get("Location")
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("add: got %d %q %s", rec.Code, added, rec.Body.String())
	}
	ps, _ := svc.ListProducts(ctx, owner.Workspace.ID)
	if len(ps) != 1 || ps[0].ImageUpdatedAt == nil {
		t.Fatalf("product should have a picture: %+v", ps)
	}
	id := itoa(ps[0].ID)
	if added != "/products?msg=added&product="+id {
		t.Fatalf("add lands on %q, want the new product", added)
	}

	// The list shows the thumbnail; the image is served safely.
	page := send(owner, list, http.MethodGet, "/products?msg=added", nil, "").Body.String()
	if !strings.Contains(page, `src="/products/`+id+`/image?v=`) || !strings.Contains(page, "The product was added.") {
		t.Error("products page should show the picture")
	}
	rec = send(owner, list, http.MethodGet, "/products/"+id+"/image?v=1", nil, "")
	if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), pic) {
		t.Fatalf("serve: got %d", rec.Code)
	}
	for k, want := range map[string]string{
		"Content-Type": "image/png", "X-Content-Type-Options": "nosniff",
		"Content-Security-Policy": "default-src 'none'; sandbox",
	} {
		if got := rec.Header().Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}

	// Another workspace can't see, replace or remove it.
	if rec := send(other, list, http.MethodGet, "/products/"+id+"/image", nil, ""); rec.Code != http.StatusNotFound {
		t.Errorf("other workspace view: want 404, got %d", rec.Code)
	}
	body, ct = multipartBody(t, nil, pngBytes(t, 5, 5))
	if rec := send(other, list, http.MethodPost, "/products/"+id+"/image", body, ct); rec.Code != http.StatusNotFound {
		t.Errorf("other workspace upload: want 404, got %d", rec.Code)
	}
	if rec := send(other, list, http.MethodPost, "/products/"+id+"/image/delete", nil, ""); rec.Code != http.StatusNotFound {
		t.Errorf("other workspace remove: want 404, got %d", rec.Code)
	}

	// Replace, with bad uploads refused first.
	body, ct = multipartBody(t, nil, []byte("GIF89a not really"))
	if rec := send(owner, list, http.MethodPost, "/products/"+id+"/image", body, ct); rec.Header().Get("Location") != "/products?error=image-type&product="+id {
		t.Errorf("bad replace: got %q", rec.Header().Get("Location"))
	}
	body, ct = multipartBody(t, nil, make([]byte, services.MaxProductImageBytes+100))
	if rec := send(owner, list, http.MethodPost, "/products/"+id+"/image", body, ct); rec.Header().Get("Location") != "/products?error=image-large&product="+id {
		t.Errorf("too big: got %q", rec.Header().Get("Location"))
	}
	pic2 := pngBytes(t, 8, 8)
	body, ct = multipartBody(t, nil, pic2)
	if rec := send(owner, list, http.MethodPost, "/products/"+id+"/image", body, ct); rec.Header().Get("Location") != "/products?msg=image&product="+id {
		t.Fatalf("replace: got %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if rec := send(owner, list, http.MethodGet, "/products/"+id+"/image", nil, ""); !bytes.Equal(rec.Body.Bytes(), pic2) {
		t.Error("replaced picture not served")
	}

	// Remove.
	if rec := send(owner, list, http.MethodPost, "/products/"+id+"/image/delete", nil, ""); rec.Header().Get("Location") != "/products?msg=image-removed&product="+id {
		t.Fatalf("remove: got %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if rec := send(owner, list, http.MethodGet, "/products/"+id+"/image", nil, ""); rec.Code != http.StatusNotFound {
		t.Errorf("removed picture: want 404, got %d", rec.Code)
	}

	// A product without a picture can still be added with the plain form.
	body, ct = multipartBody(t, map[string]string{"name": "Drip", "price": "3"}, nil)
	if rec := send(owner, add, http.MethodPost, "/addproduct", body, ct); rec.Code != http.StatusSeeOther {
		t.Errorf("add without picture: got %d %s", rec.Code, rec.Body.String())
	}
}
