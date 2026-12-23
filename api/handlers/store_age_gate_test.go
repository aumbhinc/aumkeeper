package handlers

import "testing"

// After the age check, a visitor goes back only to a page of the same
// store (#1166): never another store, another site or a crafted path.
func TestSafeStoreReturn(t *testing.T) {
	for next, want := range map[string]string{
		"/shop/smoke":              "/shop/smoke",
		"/shop/smoke/p/7":          "/shop/smoke/p/7",
		"/shop/smoke?q=glass":      "/shop/smoke?q=glass",
		"":                         "/shop/smoke",
		"/shop/smokey":             "/shop/smoke",
		"/shop/other/p/1":          "/shop/smoke",
		"https://example.com":      "/shop/smoke",
		"//example.com/shop/smoke": "/shop/smoke",
		"/shop/smoke//example.com": "/shop/smoke",
		"/shop/smoke/\\example":    "/shop/smoke",
		"/admin":                   "/shop/smoke",
	} {
		if got := safeStoreReturn("smoke", next); got != want {
			t.Errorf("safeStoreReturn(%q) = %q, want %q", next, got, want)
		}
	}
}
