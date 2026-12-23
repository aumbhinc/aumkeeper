package menufetch

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestOnlyPublicAddresses(t *testing.T) {
	for at, want := range map[string]bool{
		"93.184.216.34:443": true, "93.184.216.34:80": true, "[2606:4700::6810:1]:443": true,
		"93.184.216.34:8080": false, "127.0.0.1:443": false, "10.0.0.5:443": false, "172.16.3.4:80": false, "192.168.1.1:80": false,
		"169.254.169.254:80": false, "100.64.0.1:443": false, "0.0.0.0:80": false, "224.0.0.1:80": false, "255.255.255.255:80": false,
		"[::1]:443": false, "[fdaa::3]:443": false, "[fe80::1]:443": false, "[::ffff:127.0.0.1]:443": false, "[::ffff:10.0.0.1]:80": false,
		"[64:ff9b::a00:1]:443": false, "[2002:a00:1::]:443": false,
		"192.88.99.1:443": false, "[::a00:1]:443": false, "[::ffff:0:a00:1]:443": false, "[fec0::1]:443": false,
	} {
		if got := public(netip.MustParseAddrPort(at)); got != want {
			t.Errorf("public(%s) = %v", at, got)
		}
	}
}

func TestAddress(t *testing.T) {
	if u, err := Address(" example.com/menu "); err != nil || u.String() != "https://example.com/menu" {
		t.Errorf("%v %v", u, err)
	}
	for _, bad := range []string{"", "file:///etc/passwd", "ftp://example.com", "https://user:pw@example.com", "https://", "javascript:alert(1)"} {
		if _, err := Address(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

// The real check refuses this machine, whether named directly or reached by
// a redirect from an allowed address.
func TestGetRefusesOurOwnNetwork(t *testing.T) {
	reached := false
	inside := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	defer inside.Close()
	var known *Error
	if _, err := (Fetcher{}).Get(context.Background(), inside.URL); !errors.As(err, &known) || !strings.Contains(known.Message, "public web page") {
		t.Errorf("a local address: %v", err)
	}
	outside := httptest.NewServer(http.RedirectHandler(inside.URL, http.StatusFound))
	defer outside.Close()
	at := netip.MustParseAddrPort(strings.TrimPrefix(outside.URL, "http://"))
	f := Fetcher{allow: func(to netip.AddrPort) bool { return to == at }}
	if _, err := f.Get(context.Background(), outside.URL); !errors.As(err, &known) || !strings.Contains(known.Message, "public web page") {
		t.Errorf("a redirect inside: %v", err)
	}
	if reached {
		t.Error("the inside server was reached")
	}
}

func TestGet(t *testing.T) {
	big := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/no":
			w.WriteHeader(http.StatusForbidden)
		case big:
			w.Write(make([]byte, MaxBytes+1))
		default:
			w.Write([]byte("menu"))
		}
	}))
	defer srv.Close()
	f := Fetcher{allow: func(netip.AddrPort) bool { return true }}
	if b, err := f.Get(context.Background(), srv.URL); err != nil || string(b) != "menu" {
		t.Errorf("%q %v", b, err)
	}
	if _, err := f.Get(context.Background(), srv.URL+"/no"); err == nil || !strings.Contains(err.Error(), "403") {
		t.Errorf("a refusal: %v", err)
	}
	big = true
	if _, err := f.Get(context.Background(), srv.URL); err == nil || !strings.Contains(err.Error(), "10 MB") {
		t.Errorf("a huge page: %v", err)
	}
}

// A page written to be slow is read as fast as any other: the time grows with
// its size, not with its square (review of #1404).
func TestTextIsLinear(t *testing.T) {
	for _, bit := range []string{"<svg><!---->", "<svg>", "<script>", "<!--", "<", "<a ", "</svg", "<title><style>", "<s>", "<s></span>", "&amp", "<svg></svg", "x\n", "&\n", "a<p>", "\n", "4<sup>99</sup>"} {
		page := []byte(strings.Repeat(bit, MaxBytes/len(bit)))
		began := time.Now()
		Text(page, 120_000)
		if took := time.Since(began); took > 20*time.Second {
			t.Errorf("10 MB of %q took %s", bit, took)
		}
	}
}

func TestTextKeepsPrices(t *testing.T) {
	if got := Text([]byte("<P>Under <$5: Tea</P><svg>Mug $3"), 1000); got != "Under <$5: Tea\nMug $3" {
		t.Errorf("got %q", got)
	}
}

func TestText(t *testing.T) {
	got := Text([]byte(`<html><head><title>x</title><script>var a="<p>no</p>"</script></head><body><!-- hidden 9.99 --><nav>Home</nav>
<h2>Sides</h2><p>Mac <b>&amp;</b> Cheese<br>$3.49</p><style>p{}</style><svg><text>no</text></svg>
<script type="application/ld+json">{"name":"Fries","price":"2.99"}</script></body>`), 1000)
	if want := "Home\nSides\nMac & Cheese\n$3.49\n{\"name\":\"Fries\",\"price\":\"2.99\"}"; got != want {
		t.Errorf("got %q", got)
	}
}

// A 10 MB page of tiny lines must not take hundreds of megabytes: several can
// be read at once on a 1 GB machine (review of #1404).
func TestTextMemory(t *testing.T) {
	for _, bit := range []string{"x\n", "&\n", "a<p>", "\n", "x"} {
		page := []byte(strings.Repeat(bit, MaxBytes/len(bit)))
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		if got := Text(page, 120_000); len(got) > 121_000 {
			t.Errorf("%q: %d bytes kept", bit, len(got))
		}
		runtime.ReadMemStats(&after)
		if mb := (after.TotalAlloc - before.TotalAlloc) >> 20; mb > 60 {
			t.Errorf("%q: %d MB allocated for a 10 MB page", bit, mb)
		}
	}
}

func TestTextWordsAndCents(t *testing.T) {
	for page, want := range map[string]string{
		"<b>T</b>ea <span>hot</span><span>$2</span>": "Tea hot $2",
		"Burger $4<sup>99</sup><p>Fries":             "Burger $4.99\nFries",
		"Burger <s>$12</s> <span>$9</span>":          "Burger $9",
		"Burger $4 <sup>99</sup>":                    "Burger $4.99",
		"Burger <del>$12":                            "Burger $12",
		"Tea&nbsp;&amp;  Toast<br>50&cent;":          "Tea & Toast\n50¢",
	} {
		if got := Text([]byte(page), 1000); got != want {
			t.Errorf("%q: %q, want %q", page, got, want)
		}
	}
}

func TestRedirectDoesNotPassTheAddressOn(t *testing.T) {
	referer := "unset"
	next := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { referer = r.Header.Get("Referer") }))
	defer next.Close()
	first := httptest.NewServer(http.RedirectHandler(next.URL, http.StatusFound))
	defer first.Close()
	f := Fetcher{allow: func(netip.AddrPort) bool { return true }}
	if _, err := f.Get(context.Background(), first.URL+"/menu?token=SECRET"); err != nil || referer != "" {
		t.Errorf("referer %q, %v", referer, err)
	}
}
