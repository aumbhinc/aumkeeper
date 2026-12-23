package flycerts

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const secret = "FlyV1 super-secret-token"

func newTest(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c := New("myapp", secret, srv.Client())
	c.endpoint = srv.URL
	c.backoff = time.Millisecond
	return c
}

func reply(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(body))
}

func TestAdd(t *testing.T) {
	c := newTest(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+secret {
			t.Error("missing auth")
		}
		var req struct {
			Query     string
			Variables map[string]string
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if !strings.Contains(req.Query, "addCertificate") || req.Variables["hostname"] != "shop.example.com" || req.Variables["appId"] != "myapp" {
			t.Errorf("bad request %+v", req)
		}
		reply(w, `{"data":{"addCertificate":{"certificate":{"id":"cert_1","hostname":"shop.example.com"}}}}`)
	})
	id, err := c.Add(context.Background(), "shop.example.com")
	if err != nil || id != "cert_1" {
		t.Fatalf("got %q %v", id, err)
	}
}

func TestAddIdempotent(t *testing.T) {
	c := newTest(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Query string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		if strings.Contains(req.Query, "addCertificate") {
			reply(w, `{"data":null,"errors":[{"message":"Hostname already exists on this app"}]}`)
			return
		}
		reply(w, `{"data":{"app":{"certificate":{"id":"cert_9","configured":false,"issued":{"nodes":[]}}}}}`)
	})
	id, err := c.Add(context.Background(), "shop.example.com")
	if err != nil || id != "cert_9" {
		t.Fatalf("got %q %v", id, err)
	}
}

func TestAddOtherErrorFails(t *testing.T) {
	c := newTest(t, func(w http.ResponseWriter, r *http.Request) {
		reply(w, `{"errors":[{"message":"quota exceeded"}]}`)
	})
	if _, err := c.Add(context.Background(), "a.example.com"); err == nil {
		t.Fatal("want error")
	}
}

func TestStatus(t *testing.T) {
	tests := []struct {
		name   string
		body   string
		issued bool
	}{
		{"issued", `{"data":{"app":{"certificate":{"id":"c","configured":true,"clientStatus":"Ready","issued":{"nodes":[{"type":"ecdsa"}]}}}}}`, true},
		{"configured not issued", `{"data":{"app":{"certificate":{"id":"c","configured":true,"issued":{"nodes":[]}}}}}`, false},
		{"issued not configured", `{"data":{"app":{"certificate":{"id":"c","configured":false,"issued":{"nodes":[{"type":"rsa"}]}}}}}`, false},
		{"no cert", `{"data":{"app":{"certificate":null}}}`, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := newTest(t, func(w http.ResponseWriter, r *http.Request) { reply(w, tc.body) })
			st, err := c.Status(context.Background(), "shop.example.com")
			if err != nil {
				t.Fatal(err)
			}
			if st.Issued != tc.issued {
				t.Fatalf("issued=%v want %v", st.Issued, tc.issued)
			}
			if !st.Issued && st.Detail == "" {
				t.Fatal("want detail when not issued")
			}
		})
	}
}

func TestDelete(t *testing.T) {
	var got string
	c := newTest(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Query string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		got = req.Query
		reply(w, `{"data":{"deleteCertificate":{"app":{"name":"myapp"}}}}`)
	})
	if err := c.Delete(context.Background(), "shop.example.com"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "deleteCertificate") {
		t.Fatal("wrong mutation")
	}
}

func TestDeleteNotFoundIsSuccess(t *testing.T) {
	c := newTest(t, func(w http.ResponseWriter, r *http.Request) {
		reply(w, `{"errors":[{"message":"Could not find certificate (not found)"}]}`)
	})
	if err := c.Delete(context.Background(), "shop.example.com"); err != nil {
		t.Fatal(err)
	}
}

func TestRetryOn5xx(t *testing.T) {
	var n int32
	c := newTest(t, func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&n, 1) < 3 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		reply(w, `{"data":{"deleteCertificate":{"app":{"name":"myapp"}}}}`)
	})
	if err := c.Delete(context.Background(), "x.example.com"); err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Fatalf("attempts=%d", n)
	}
}

func TestPersistent5xxFails(t *testing.T) {
	var n int32
	c := newTest(t, func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&n, 1)
		w.WriteHeader(http.StatusInternalServerError)
	})
	if err := c.Delete(context.Background(), "x.example.com"); err == nil || n != maxAttempts {
		t.Fatalf("err=%v attempts=%d", err, n)
	}
}

func TestTokenNotLeaked(t *testing.T) {
	cases := map[string]http.HandlerFunc{
		"401": func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(r.Header.Get("Authorization")))
		},
		"500": func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(500)
			_, _ = w.Write([]byte(r.Header.Get("Authorization")))
		},
		"garbage": func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(r.Header.Get("Authorization"))) },
	}
	for name, h := range cases {
		t.Run(name, func(t *testing.T) {
			c := newTest(t, h)
			_, err := c.Add(context.Background(), "a.example.com")
			if err == nil {
				t.Fatal("want error")
			}
			if strings.Contains(err.Error(), "super-secret") {
				t.Fatalf("token leaked: %v", err)
			}
		})
	}
	// Network failure.
	c := New("myapp", secret, &http.Client{Timeout: time.Second})
	c.endpoint = "http://127.0.0.1:1"
	c.backoff = time.Millisecond
	if _, err := c.Add(context.Background(), "a.example.com"); err == nil || strings.Contains(err.Error(), "super-secret") {
		t.Fatalf("err=%v", err)
	}
}

func TestRequiredRecords(t *testing.T) {
	r := RequiredRecords("myapp", "shop.example.com", nil, false)
	if len(r) != 1 || r[0].Type != "CNAME" || r[0].Value != "myapp.fly.dev" {
		t.Fatalf("%+v", r)
	}
	r = RequiredRecords("myapp", "example.com", []string{"1.2.3.4", "2a09::1"}, true)
	if len(r) != 2 || r[0].Type != "A" || r[1].Type != "AAAA" {
		t.Fatalf("%+v", r)
	}
	if !IsApex("example.com") || IsApex("shop.example.com") {
		t.Fatal("IsApex")
	}
}
