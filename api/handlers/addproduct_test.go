package handlers

import (
	"bytes"
	"html/template"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"aumkeeper/api"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

func addProductPage(t *testing.T) http.Handler {
	t.Helper()
	tpl := template.New("").Funcs(api.FuncMap())
	template.Must(tpl.ParseGlob("../templates/*.html"))
	template.Must(tpl.ParseGlob("../templates/partials/*.html"))
	return NewAddProductHandler(render.NewRenderer(tpl, false), nil)
}

// inOrder fails unless every snippet is in body, each after the one before.
func inOrder(t *testing.T, body string, snippets ...string) {
	t.Helper()
	at := 0
	for _, s := range snippets {
		i := strings.Index(body[at:], s)
		if i < 0 {
			t.Fatalf("%q missing or out of order (searched from byte %d)", s, at)
		}
		at += i + len(s)
	}
}

const moreDetailsOpen = `<details class="card more-details" open>`
const moreDetailsClosed = `<details class="card more-details">`

// From New Sale, the four fields a first sale needs come first and the
// optional ones wait, closed, under "More details".
func TestAddProductFromSaleShowsEssentialsFirst(t *testing.T) {
	h := addProductPage(t)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/addproduct?next=order", nil))
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	inOrder(t, body,
		`<h2 class="card-title">What are you selling?</h2>`,
		`<label for="name">Product name</label>`,
		`<label for="price">Selling price ($)</label>`, `id="price" name="price" required="required"`,
		`<label for="stockQuantity">Stock on hand</label>`, `id="stockQuantity" name="stockQuantity" required="required"`,
		`<label for="cost">Cost ($)</label>`,
		`name="confirmBelowCost"`,
		moreDetailsClosed, `<summary>More details`,
		`id="image" name="image"`, `<label for="barcode">`, `<label for="sku">`, `<label for="brand">`,
		`<label for="category">`, `<label for="description">`, `<label for="wholesalePrice">`,
		`<label for="reorderLevel">`, `<label for="unit">`, `id="family"`,
		`</details>`,
		`Save and return to sale`,
	)
	for _, absent := range []string{`id="status"`, `Pricing &amp; stock`, moreDetailsOpen} {
		if strings.Contains(body, absent) {
			t.Errorf("quick form from sale should not contain %q", absent)
		}
	}
	for _, once := range []string{`id="name"`, `id="price"`, `id="cost"`, `id="stockQuantity"`, `id="image"`, `id="sku"`} {
		if n := strings.Count(body, once); n != 1 {
			t.Errorf("%s appears %d times, want 1", once, n)
		}
	}
}

// The regular Products > Add product form keeps its full layout.
func TestAddProductFullFormUnchanged(t *testing.T) {
	h := addProductPage(t)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/addproduct", nil))
	body := rec.Body.String()
	inOrder(t, body,
		`Product photo`, `id="image" name="image"`,
		`<h2 class="card-title">Details</h2>`, `<label for="name">`, `<label for="barcode">`, `<label for="sku">`,
		`id="family"`,
		`Pricing &amp; stock`, `<label for="price">`, `<label for="cost">`, `<label for="stockQuantity">`, `<label for="status">`,
		`Save product`,
	)
	if strings.Contains(body, `<details class="card more-details"`) || strings.Contains(body, "What are you selling?") {
		t.Error("full form should not use the quick layout")
	}
	// A price is asked for here too (#1619); stock is only asked for on the
	// way to a sale.
	if !strings.Contains(body, `name="price" required="required"`) {
		t.Error("price should be required")
	}
	if strings.Contains(body, `name="stockQuantity" required`) {
		t.Error("stock is optional outside the sale flow")
	}
}

// The full form refuses an empty price and keeps what was typed (#1619).
// An explicit 0 and a real price pass validation and reach the save, which
// this handler answers with 503 for lack of a database.
func TestAddProductFullFormAsksForAPrice(t *testing.T) {
	h := addProductPage(t)
	post := func(price string) *httptest.ResponseRecorder {
		t.Helper()
		form := url.Values{"name": {"Honey cake"}, "price": {price}, "stockQuantity": {"7"}}
		req := httptest.NewRequest(http.MethodPost, "/addproduct", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	rec := post("")
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("empty price: status %d, want 422", rec.Code)
	}
	for _, want := range []string{`aria-describedby="price-error"`, "Enter the selling price, including 0.00 for a free item.", `value="Honey cake"`, `value="7"`} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("empty price: page missing %q", want)
		}
	}
	for _, price := range []string{"0", "0.00", "12.50"} {
		if rec := post(price); rec.Code != http.StatusServiceUnavailable {
			t.Errorf("price %q: status %d, want it to reach the save", price, rec.Code)
		}
	}
}

// A mistake in a hidden optional field opens "More details" so the owner
// can see it; mistakes in the essentials leave it closed.
func TestAddProductFromSaleOpensMoreDetailsOnItsErrors(t *testing.T) {
	h := addProductPage(t)
	post := func(form url.Values) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/addproduct?next=order", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("status %d, want 422", rec.Code)
		}
		return rec.Body.String()
	}

	body := post(url.Values{"name": {"Breakfast Tea"}})
	if !strings.Contains(body, moreDetailsClosed) {
		t.Error("missing price and stock should leave More details closed")
	}
	// The "choose the picture again" hint sits by the error summary, not
	// inside the closed section.
	inOrder(t, body, `role="alert"`, `id="picture-again"`, "choose it again", `What are you selling?`, moreDetailsClosed)
	inOrder(t, body, `role="alert"`, `value="Breakfast Tea"`,
		`aria-invalid="true" aria-describedby="price-error"`, "Enter the selling price",
		`aria-invalid="true" aria-describedby="stockQuantity-error"`, "Enter at least 1 in stock")

	body = post(url.Values{"name": {"Tea"}, "price": {"4"}, "stockQuantity": {"2"}, "reorderLevel": {"two"}})
	if !strings.Contains(body, moreDetailsOpen) {
		t.Error("an error in reorder level should open More details")
	}
	inOrder(t, body, moreDetailsOpen, `aria-invalid="true" aria-describedby="reorderLevel-error"`, "Enter a whole number")
}

func multipartProduct(t *testing.T, imageSize int) (*bytes.Buffer, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	part, err := mw.CreateFormFile("image", "photo.jpg")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(bytes.Repeat([]byte{0xff}, imageSize)); err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{"name": "Breakfast Tea", "price": "10.00", "cost": "4.00", "stockQuantity": "5"} {
		if err := mw.WriteField(k, v); err != nil {
			t.Fatal(err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	return &buf, mw.FormDataContentType()
}

// A picture just over 5 MB is rejected without throwing away what the
// owner typed.
func TestAddProductTooLargePictureKeepsEnteredValues(t *testing.T) {
	h := addProductPage(t)
	body, ctype := multipartProduct(t, services.MaxProductImageBytes+1)
	req := httptest.NewRequest(http.MethodPost, "/addproduct?next=order", body)
	req.Header.Set("Content-Type", ctype)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	page := rec.Body.String()
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status %d, want 422", rec.Code)
	}
	for _, want := range []string{
		`value="Breakfast Tea"`, `value="10.00"`, `value="4.00"`, `value="5"`,
		moreDetailsOpen, `aria-describedby="image-hint image-error" aria-invalid="true"`,
		`<div class="error-msg" id="image-error">Pictures can be up to 5 MB. Choose a smaller one.</div>`,
		`action="/addproduct?next=order"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("page missing %q", want)
		}
	}
}

// Past the request limit the other fields can't be read, so the page says
// the picture is too large and stays on the sale flow.
func TestAddProductPictureOverRequestLimit(t *testing.T) {
	h := addProductPage(t)
	body, ctype := multipartProduct(t, maxUploadBody+1)
	req := httptest.NewRequest(http.MethodPost, "/addproduct?next=order", body)
	req.Header.Set("Content-Type", ctype)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status %d, want 413", rec.Code)
	}
	for _, want := range []string{"That picture is too large.", `id="image-error"`, `action="/addproduct?next=order"`, "Save and return to sale"} {
		if !strings.Contains(rec.Body.String(), want) {
			t.Errorf("page missing %q", want)
		}
	}
}

// With photo fill on, the photo and "Fill from photo" stay in the first
// card from New Sale; snap a picture, let Claude fill the fields, save.
func TestAddProductFromSaleKeepsPhotoFillVisible(t *testing.T) {
	h := addProductPage(t).(*AddProductHandler)
	h.PhotoAI = true
	owner := domain.Account{User: domain.User{ID: 1}, Role: domain.RoleOwner, Workspace: &domain.Workspace{ID: 7}}
	req := httptest.NewRequest(http.MethodGet, "/addproduct?next=order", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req.WithContext(WithAccount(req.Context(), owner)))
	body := rec.Body.String()
	inOrder(t, body, `What are you selling?`, `id="image" name="image"`, `id="photo-fill"`, `<label for="name">`, moreDetailsClosed,
		`<summary>More details <span class="hint">(optional: barcode, SKU, category)</span>`, `<label for="barcode">`)
	if n := strings.Count(body, `id="image"`); n != 1 {
		t.Errorf("picture input appears %d times, want 1", n)
	}
}

// The compact padding for a closed variants block must not shrink the
// More details card, which also holds the variants block.
func TestAddProductMoreDetailsKeepsCardPadding(t *testing.T) {
	rec := httptest.NewRecorder()
	addProductPage(t).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/addproduct?next=order", nil))
	if !strings.Contains(rec.Body.String(), `.product-form .card:not(.more-details):has(>.master:not([open])){padding-block:10px}`) {
		t.Error("closed-variants padding rule should exclude .more-details")
	}
}
