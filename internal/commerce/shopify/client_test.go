package shopify

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestShopHost(t *testing.T) {
	for _, host := range []string{"localhost", "https://good.myshopify.com", "good.myshopify.com.evil.test", "good.myshopify.com:443", "good.myshopify.com/path"} {
		if _, err := NewClient(host, "token"); err == nil {
			t.Fatalf("accepted invalid host %q", host)
		}
	}
}

func TestProducts(t *testing.T) {
	c, err := NewClient("good.myshopify.com", "test-token")
	if err != nil {
		t.Fatal(err)
	}
	c.client.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		if r.URL.Host != "good.myshopify.com" || r.Header.Get("X-Shopify-Access-Token") != "test-token" || !strings.Contains(string(body), "query Products") || strings.Contains(string(body), "mutation") {
			t.Fatal("unexpected request")
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"data":{"products":{"nodes":[{"id":"gid://shopify/Product/1","title":"Example"}],"pageInfo":{"hasNextPage":true,"endCursor":"next"}}}}`))}, nil
	})
	page, err := c.Products(context.Background(), nil)
	if err != nil || len(page.Nodes) != 1 || page.PageInfo.EndCursor != "next" {
		t.Fatalf("unexpected page: %+v, %v", page, err)
	}
}
