package customdomain

import (
	"errors"
	"testing"
)

func TestNormalize(t *testing.T) {
	reserved := []string{"aumkeeper.com", "shops.aumkeeper.com"}
	cases := []struct {
		in, want string
		err      error
	}{
		{"Shop.Example.com", "shop.example.com", nil},
		{"https://www.example.com/path?q=1", "www.example.com", nil},
		{"example.com.", "example.com", nil},
		{"example.com:443", "example.com", nil},
		{"xn--bcher-kva.example", "xn--bcher-kva.example", nil},
		{"", "", ErrInvalid},
		{"localhost", "", ErrInvalid},
		{"192.168.1.1", "", ErrInvalid},
		{"-bad.example.com", "", ErrInvalid},
		{"bücher.example", "", ErrInvalid},
		{"a..b.com", "", ErrInvalid},
		{"aumkeeper.com", "", ErrReserved},
		{"x.shops.aumkeeper.com", "", ErrReserved},
		{"app.fly.dev", "", ErrReserved},
		{"notaumkeeper.com", "notaumkeeper.com", nil},
	}
	for _, c := range cases {
		got, err := Normalize(c.in, reserved)
		if !errors.Is(err, c.err) || got != c.want {
			t.Errorf("Normalize(%q) = %q, %v; want %q, %v", c.in, got, err, c.want, c.err)
		}
	}
}
