package shopify

import (
	"bytes"
	"testing"
)

func TestCredentialTenantBinding(t *testing.T) {
	key := bytes.Repeat([]byte{42}, 32)
	const shop = "good.myshopify.com"
	data, err := seal(key, 1, shop, "secret")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte("secret")) {
		t.Fatal("plaintext credential")
	}
	token, err := unseal(key, 1, shop, data)
	if err != nil || token != "secret" {
		t.Fatal("credential round trip failed")
	}
	if _, err := unseal(key, 2, shop, data); err == nil {
		t.Fatal("cross-tenant credential accepted")
	}
	if _, err := unseal(key, 1, "other.myshopify.com", data); err == nil {
		t.Fatal("cross-shop credential accepted")
	}
	data[len(data)-1] ^= 1
	if _, err := unseal(key, 1, shop, data); err == nil {
		t.Fatal("tampered credential accepted")
	}
}
