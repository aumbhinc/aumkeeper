package handlers

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// checkoutQuote contains no customer contact information. Its signature
// binds the reviewed cart and total to one storefront and expiration.
type checkoutQuote struct {
	RequestOnly bool `json:",omitempty"`
	WorkspaceID int
	Slug        string
	Items       []cartQuantity
	Total       int64
	UnitPrices  []int64
	Tax         int64
	// TaxIncluded means Tax is inside the prices, not added to them.
	TaxIncluded bool `json:",omitempty"`
	// TaxCodes says how each item is taxed (domain.LineTax.Code), "" for
	// the standard rate. Left out when no item has a tax category (#1536).
	TaxCodes []string `json:",omitempty"`
	Expires  int64
	Token    string
}

var errCheckoutQuote = errors.New("invalid or expired checkout quote")

// errCheckoutExpired is a quote this store signed that is past its time. It
// can't place an order, but it still names the one it may have placed.
var errCheckoutExpired = errors.New("expired checkout quote")

func signCheckoutQuote(key []byte, q checkoutQuote, now time.Time) (string, error) {
	if len(key) < 32 || q.WorkspaceID <= 0 || q.Slug == "" || len(q.Items) == 0 || len(q.Items) > 50 || q.Total < 0 {
		return "", errCheckoutQuote
	}
	if len(q.UnitPrices) != len(q.Items) || (q.TaxCodes != nil && len(q.TaxCodes) != len(q.Items)) || q.Tax < 0 || q.Tax > q.Total {
		return "", errCheckoutQuote
	}
	seen := make(map[int]bool)
	var subtotal int64
	for i, item := range q.Items {
		price := q.UnitPrices[i]
		if item.ID <= 0 || seen[item.ID] || item.Quantity < 1 || item.Quantity > 100 || price < 0 || price > 999999999999 {
			return "", errCheckoutQuote
		}
		seen[item.ID] = true
		subtotal += price * int64(item.Quantity)
	}
	if !q.TaxIncluded {
		subtotal += q.Tax
	}
	if subtotal != q.Total || q.Total > 999999999999 {
		return "", errCheckoutQuote
	}
	var nonce [24]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", err
	}
	q.Token = hex.EncodeToString(nonce[:])
	q.Expires = now.Add(15 * time.Minute).Unix()
	raw, err := json.Marshal(q)
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha256.New, key)
	mac.Write(raw)
	return base64.RawURLEncoding.EncodeToString(raw) + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil)), nil
}

func verifyCheckoutQuote(key []byte, signed string, workspaceID int, slug string, now time.Time) (checkoutQuote, error) {
	var q checkoutQuote
	if len(key) < 32 || len(signed) > 8192 {
		return q, errCheckoutQuote
	}
	payload, signature, ok := strings.Cut(signed, ".")
	if !ok {
		return q, errCheckoutQuote
	}
	raw, e1 := base64.RawURLEncoding.DecodeString(payload)
	sig, e2 := base64.RawURLEncoding.DecodeString(signature)
	if e1 != nil || e2 != nil {
		return q, errCheckoutQuote
	}
	mac := hmac.New(sha256.New, key)
	mac.Write(raw)
	if !hmac.Equal(sig, mac.Sum(nil)) || json.Unmarshal(raw, &q) != nil || q.WorkspaceID != workspaceID || q.Slug != slug {
		return checkoutQuote{}, errCheckoutQuote
	}
	if q.Expires <= now.Unix() {
		return q, errCheckoutExpired
	}
	return q, nil
}
