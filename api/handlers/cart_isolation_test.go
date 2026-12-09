package handlers

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestCartCookieTenantIsolation(t *testing.T) {
	raw, err := json.Marshal(cartCookie{WorkspaceID: 7, Items: []cartQuantity{{ID: 42, Quantity: 2}}})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, "/shop/test/cart", nil)
	r.AddCookie(&http.Cookie{Name: "aum_cart", Value: base64.RawURLEncoding.EncodeToString(raw)})
	if got := readCartCookie(r, 7); len(got) != 1 || got[0].ID != 42 || got[0].Quantity != 2 {
		t.Fatalf("owner cart: %v", got)
	}
	if got := readCartCookie(r, 8); len(got) != 0 {
		t.Fatal("foreign cart accepted")
	}
}
