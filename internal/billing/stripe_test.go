package billing

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func fakeStripe(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c := NewClient("sk_test_123")
	c.BaseURL = srv.URL
	return c
}

func TestCheckoutSendsTheRightRequest(t *testing.T) {
	expiration := time.Unix(1_800_000_000, 0)
	c := fakeStripe(t, func(w http.ResponseWriter, r *http.Request) {
		if user, _, _ := r.BasicAuth(); user != "sk_test_123" {
			t.Errorf("auth user %q", user)
		}
		if got := r.Header.Get("Idempotency-Key"); got != "checkout-42" {
			t.Errorf("idempotency key %q", got)
		}
		r.ParseForm()
		for k, want := range map[string]string{
			"mode": "subscription", "customer": "cus_1", "line_items[0][price]": "price_1",
			"client_reference_id": "42", "subscription_data[metadata][workspace_id]": "42",
			"success_url": "https://app/ok", "cancel_url": "https://app/no",
			"expires_at": "1800000000", "line_items[0][quantity]": "3",
		} {
			if got := r.PostForm.Get(k); got != want {
				t.Errorf("%s = %q, want %q", k, got, want)
			}
		}
		json.NewEncoder(w).Encode(map[string]string{"url": "https://checkout.stripe.com/x"})
	})
	u, err := c.CreateCheckoutSession(context.Background(), CheckoutParams{
		CustomerID: "cus_1", PriceID: "price_1", WorkspaceID: 42, Quantity: 3,
		SuccessURL: "https://app/ok", CancelURL: "https://app/no",
		ExpiresAt: expiration, IdempotencyKey: "checkout-42",
	})
	if err != nil || u != "https://checkout.stripe.com/x" {
		t.Fatalf("%q %v", u, err)
	}
}

func TestHasOpenSubscriptionChecksAllPages(t *testing.T) {
	c := fakeStripe(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != http.MethodGet || r.URL.Path != "/v1/subscriptions" || q.Get("customer") != "cus_1" || q.Get("status") != "all" {
			t.Errorf("unexpected subscription list request: %s %s", r.Method, r.URL)
		}
		switch q.Get("starting_after") {
		case "":
			_, _ = w.Write([]byte(`{"data":[{"id":"sub_old","status":"canceled"}],"has_more":true}`))
		case "sub_old":
			_, _ = w.Write([]byte(`{"data":[{"id":"sub_new","status":"incomplete"}],"has_more":false}`))
		default:
			t.Errorf("bad cursor: %s", q.Get("starting_after"))
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	if open, err := c.HasOpenSubscription(context.Background(), "cus_1"); err != nil || !open {
		t.Fatalf("listed subscriptions: open=%v err=%v", open, err)
	}
}

func TestCustomerIsIdempotent(t *testing.T) {
	c := fakeStripe(t, func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Idempotency-Key"); got != "customer-ws-7" {
			t.Errorf("idempotency key %q", got)
		}
		json.NewEncoder(w).Encode(map[string]string{"id": "cus_7"})
	})
	if id, err := c.CreateCustomer(context.Background(), 7, "a@b.com", "A"); err != nil || id != "cus_7" {
		t.Fatalf("%q %v", id, err)
	}
}

func TestStripeErrorsAreReturned(t *testing.T) {
	c := fakeStripe(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		w.Write([]byte(`{"error":{"type":"invalid_request_error","message":"No such price"}}`))
	})
	_, err := c.CreateCheckoutSession(context.Background(), CheckoutParams{})
	var se *Error
	if !errors.As(err, &se) || se.Status != 400 || se.Message != "No such price" {
		t.Fatalf("got %v", err)
	}
}

func TestVerifyEvent(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	payload := []byte(`{"id":"evt_1","type":"customer.subscription.updated","data":{"object":{"id":"sub_1"}}}`)
	sig := Sign(payload, "whsec_x", now)

	ev, err := VerifyEvent(payload, sig, "whsec_x", now.Add(time.Minute))
	if err != nil || ev.ID != "evt_1" || ev.Type != "customer.subscription.updated" {
		t.Fatalf("valid event: %+v %v", ev, err)
	}
	bad := map[string]struct {
		payload []byte
		header  string
		secret  string
		at      time.Time
	}{
		"wrong secret":    {payload, sig, "whsec_other", now},
		"changed payload": {[]byte(`{"id":"evt_2"}`), sig, "whsec_x", now},
		"too old":         {payload, sig, "whsec_x", now.Add(10 * time.Minute)},
		"no header":       {payload, "", "whsec_x", now},
		"garbage header":  {payload, "t=abc,v1=zz", "whsec_x", now},
	}
	for name, c := range bad {
		if _, err := VerifyEvent(c.payload, c.header, c.secret, c.at); !errors.Is(err, ErrBadSignature) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestVerifyEventRejectsInvalidEnvelope(t *testing.T) {
	now := time.Unix(1800000000, 0)
	for _, payload := range []string{`{"type":"customer.subscription.updated"}`, `{"id":"evt_1"}`} {
		if _, err := VerifyEvent([]byte(payload), Sign([]byte(payload), "secret", now), "secret", now); !errors.Is(err, ErrBadSignature) {
			t.Fatalf("invalid envelope accepted: %v", err)
		}
	}
	payload := []byte(`{"id":"evt_1","type":"customer.subscription.updated"}`)
	if _, err := VerifyEvent(payload, Sign(payload, "", now), "", now); !errors.Is(err, ErrBadSignature) {
		t.Fatal("empty secret accepted")
	}
	if _, err := VerifyEvent(payload, "t=1800000000,"+Sign(payload, "secret", now), "secret", now); !errors.Is(err, ErrBadSignature) {
		t.Fatal("duplicate timestamp accepted")
	}
}
