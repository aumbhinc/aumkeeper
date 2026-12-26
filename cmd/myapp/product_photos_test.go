package main

import (
	"bytes"
	"context"
	"encoding/json"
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

// Many pictures at once (#1652): file names are matched inside the signed-in
// business only, nothing is saved without the owner's confirmation, a
// picture already there is kept unless asked, and one bad file stops only
// itself.
func TestProductPhotosFlow(t *testing.T) {
	dbURL := os.Getenv("TEST_DATABASE_URL")
	if dbURL == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	pool := isolatedPool(t, ctx, dbURL, "e2e_product_photos")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	svc := services.NewProductService(repository.NewProductRepository(repository.New(pool)))
	h := handlers.NewProductsHandler(render.NewRenderer(loadTemplates(t), false), svc)
	owner := newAccount(t, ctx, pool, "photos-owner@example.com")
	other := newAccount(t, ctx, pool, "photos-other@example.com")

	create := func(acct domain.Account, name, sku string, barcodes ...string) int {
		t.Helper()
		p, err := svc.CreateProduct(ctx, domain.Product{WorkspaceID: acct.Workspace.ID, Name: name, SKU: sku,
			Barcodes: barcodes, Price: 2, Unit: "each", Status: "active"})
		if err != nil {
			t.Fatal(err)
		}
		return p.ID
	}
	// Both businesses use the same barcode and SKU.
	cola := create(owner, "Cola", "COLA-12", "012345678905")
	chips := create(owner, "Chips", "CHIPS", "4006381333931")
	soap := create(owner, "Soap", "SOAP", "77712345678")
	theirs := create(other, "Their cola", "COLA-12", "012345678905")
	create(other, "Only theirs", "THEIRS-SKU", "99999999999")

	send := func(acct domain.Account, method, target, ctype string, body *bytes.Buffer) *httptest.ResponseRecorder {
		t.Helper()
		if body == nil {
			body = &bytes.Buffer{}
		}
		req := httptest.NewRequest(method, target, body)
		if ctype != "" {
			req.Header.Set("Content-Type", ctype)
		}
		rec := httptest.NewRecorder()
		asAccount(acct, h).ServeHTTP(rec, req)
		return rec
	}
	type match struct {
		ID         int    `json:"id"`
		Product    string `json:"product"`
		HasPicture bool   `json:"hasPicture"`
	}
	matches := func(acct domain.Account, names ...string) []match {
		t.Helper()
		b, _ := json.Marshal(map[string]any{"names": names})
		rec := send(acct, http.MethodPost, "/products/photos/match", "application/json", bytes.NewBuffer(b))
		var out struct{ Matches []match }
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusOK || len(out.Matches) != len(names) {
			t.Fatalf("match: %d %s", rec.Code, rec.Body.String())
		}
		return out.Matches
	}
	save := func(acct domain.Account, id int, fields map[string]string, file []byte) (int, string) {
		t.Helper()
		body, ct := multipartBody(t, fields, file)
		rec := send(acct, http.MethodPost, "/products/photos/"+strconv.Itoa(id), ct, body)
		return rec.Code, rec.Body.String()
	}
	picture := func(acct domain.Account, id int) []byte {
		t.Helper()
		img, err := svc.ProductImage(ctx, acct.Workspace.ID, id)
		if err != nil {
			return nil
		}
		return img.Data
	}

	got := matches(owner,
		"012345678905.jpg",     // as stored
		"12345678905 (2).jpg",  // leading zero dropped, copy ending
		"0004006381333931.jpg", // two zeros too many: not guessed
		"04006381333931-1.png", // one zero too many
		"077712345678.jpg",     // one zero added to the stored code
		"cola-12.JPG",          // SKU, any case
		"soap_2.webp",          // SKU with an ending
		"99999999999.jpg",      // only the other business has it
		"THEIRS-SKU.jpg",       // only the other business has it
		"IMG_1234.jpg", ".jpg", "a\x00b.jpg")
	want := []int{cola, cola, 0, chips, soap, cola, soap, 0, 0, 0, 0, 0}
	for i, m := range got {
		if m.ID != want[i] || m.HasPicture {
			t.Errorf("file %d: matched %+v, want product %d without a picture", i, m, want[i])
		}
	}
	if got[0].Product != "Cola" {
		t.Errorf("name: %+v", got[0])
	}
	if m := matches(other, "012345678905.jpg", "4006381333931.jpg"); m[0].ID != theirs || m[0].Product != "Their cola" || m[1].ID != 0 {
		t.Errorf("other business: %+v", m)
	}
	// Matching saves nothing.
	if picture(owner, cola) != nil {
		t.Fatal("matching saved a picture")
	}

	first, second := pngBytes(t, 20, 20), pngBytes(t, 30, 30)
	yes := map[string]string{"rights": "yes"}
	for name, fields := range map[string]map[string]string{"none": nil, "no": {"rights": "no"}, "replace only": {"replace": "yes"}} {
		if code, body := save(owner, cola, fields, first); code != http.StatusBadRequest || !strings.Contains(body, "confirm") {
			t.Errorf("save with confirmation %s: %d %s", name, code, body)
		}
	}
	if picture(owner, cola) != nil {
		t.Fatal("saved without the confirmation")
	}

	// A bad file is refused with a reason; the next still saves.
	for _, bad := range []struct {
		data []byte
		code int
		say  string
	}{
		{[]byte("<svg></svg>"), http.StatusUnprocessableEntity, "JPEG, PNG, GIF or WebP"},
		{make([]byte, services.MaxProductImageBytes+100), http.StatusRequestEntityTooLarge, "up to 5 MB"},
		{nil, http.StatusBadRequest, "No picture"},
	} {
		if code, body := save(owner, chips, yes, bad.data); code != bad.code || !strings.Contains(body, bad.say) {
			t.Errorf("bad file: %d %s, want %d %q", code, body, bad.code, bad.say)
		}
	}
	if code, body := save(owner, cola, yes, first); code != http.StatusOK {
		t.Fatalf("save: %d %s", code, body)
	}
	if !bytes.Equal(picture(owner, cola), first) || picture(owner, chips) != nil {
		t.Fatal("wrong pictures after saving")
	}
	if m := matches(owner, "012345678905.jpg"); !m[0].HasPicture {
		t.Error("the check should say the product has a picture")
	}

	// Kept unless replacing was asked for.
	if code, body := save(owner, cola, yes, second); code != http.StatusConflict || !strings.Contains(body, "kept") {
		t.Errorf("second save: %d %s, want 409", code, body)
	}
	if !bytes.Equal(picture(owner, cola), first) {
		t.Fatal("picture replaced without being asked")
	}
	if code, body := save(owner, cola, map[string]string{"rights": "yes", "replace": "yes"}, second); code != http.StatusOK {
		t.Fatalf("replace: %d %s", code, body)
	}
	if !bytes.Equal(picture(owner, cola), second) {
		t.Fatal("picture not replaced")
	}

	// The other business can neither add, replace nor read it.
	for _, fields := range []map[string]string{yes, {"rights": "yes", "replace": "yes"}} {
		if code, _ := save(other, cola, fields, first); code != http.StatusNotFound {
			t.Errorf("other business save: %d, want 404", code)
		}
		if code, _ := save(other, chips, fields, first); code != http.StatusNotFound {
			t.Errorf("other business save: %d, want 404", code)
		}
	}
	if !bytes.Equal(picture(owner, cola), second) || picture(owner, chips) != nil || picture(other, theirs) != nil {
		t.Fatal("the other business changed something")
	}
	if rec := send(other, http.MethodGet, "/products/"+strconv.Itoa(cola)+"/image?size=thumb", "", nil); rec.Code != http.StatusNotFound {
		t.Errorf("other business view: %d, want 404", rec.Code)
	}

	// A file sent under another field name is not a picture.
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	mw.WriteField("rights", "yes")
	mw.Close()
	if rec := send(owner, http.MethodPost, "/products/photos/"+strconv.Itoa(soap), mw.FormDataContentType(), &buf); rec.Code != http.StatusBadRequest {
		t.Errorf("no file: %d", rec.Code)
	}

	// The page, for a business with products and one without.
	if page := send(owner, http.MethodGet, "/products/photos", "", nil).Body.String(); !strings.Contains(page, `id="files"`) || !strings.Contains(page, "I have permission to use them") {
		t.Error("the page should offer the file picker and the confirmation")
	}
	empty := newAccount(t, ctx, pool, "photos-empty@example.com")
	if page := send(empty, http.MethodGet, "/products/photos", "", nil).Body.String(); !strings.Contains(page, "Add your products first") || strings.Contains(page, `id="files"`) {
		t.Error("a business with no products should be sent to add one")
	}
	if list := send(owner, http.MethodGet, "/products", "", nil).Body.String(); !strings.Contains(list, `href="/products/photos"`) {
		t.Error("Products should link to Add photos")
	}
}
