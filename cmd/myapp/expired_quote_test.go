package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// expiredQuote is a checkout page's signed quote as it looks once its time is
// up. A non-empty token makes it a page that placed no order.
func expiredQuote(t *testing.T, quote, key, token string) string {
	t.Helper()
	payload, _, _ := strings.Cut(quote, ".")
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		t.Fatal(err)
	}
	var q map[string]json.RawMessage
	if err := json.Unmarshal(raw, &q); err != nil {
		t.Fatal(err)
	}
	set := func(name string, v any) {
		t.Helper()
		if _, ok := q[name]; !ok {
			t.Fatalf("the quote has no %s", name)
		}
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		q[name] = b
	}
	set("Expires", time.Now().Add(-time.Minute).Unix())
	if token != "" {
		set("Token", token)
	}
	if raw, err = json.Marshal(q); err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write(raw)
	return base64.RawURLEncoding.EncodeToString(raw) + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}
