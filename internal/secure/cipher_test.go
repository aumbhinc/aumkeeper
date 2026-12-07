package secure

import (
	"strings"
	"testing"
)

const testKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=" // 32 bytes

func TestSealOpen(t *testing.T) {
	c, err := NewCipher(testKey)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := c.Seal("123-45-6789")
	b, _ := c.Seal("123-45-6789")
	if a == b {
		t.Error("two seals of the same value must differ")
	}
	if strings.Contains(a, "6789") || !IsSealed(a) {
		t.Errorf("sealed value leaks plaintext or lacks prefix: %q", a)
	}
	if got, err := c.Open(a); err != nil || got != "123-45-6789" {
		t.Fatalf("Open = %q, %v", got, err)
	}
	// A changed ciphertext must be rejected.
	tampered := a[:len(a)-2] + "AA"
	if tampered == a {
		tampered = a[:len(a)-2] + "BB"
	}
	if _, err := c.Open(tampered); err == nil {
		t.Error("tampered value opened")
	}
	if _, err := c.Open("123-45-6789"); err != ErrNotSealed {
		t.Errorf("plain value: %v", err)
	}
}

func TestNewCipherRejectsBadKeys(t *testing.T) {
	for _, k := range []string{"", "not base64!", "c2hvcnQ="} {
		if _, err := NewCipher(k); err == nil {
			t.Errorf("key %q accepted", k)
		}
	}
}
