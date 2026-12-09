// Package billing talks to Stripe: it creates checkout and billing-portal
// pages, reads subscriptions, and verifies webhook signatures. It uses
// Stripe's HTTP API directly (form-encoded requests, JSON responses).
package billing

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// DefaultBaseURL is Stripe's API. Tests point Client at a fake server.
const DefaultBaseURL = "https://api.stripe.com"

// Client calls the Stripe API with a secret key.
type Client struct {
	Key     string // sk_test_... or sk_live_...
	BaseURL string
	HTTP    *http.Client
}

// NewClient returns a client for Stripe's API.
func NewClient(secretKey string) *Client {
	return &Client{
		Key:     secretKey,
		BaseURL: DefaultBaseURL,
		HTTP:    &http.Client{Timeout: 15 * time.Second},
	}
}

// Error is an error response from Stripe.
type Error struct {
	Status  int
	Type    string `json:"type"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string {
	return fmt.Sprintf("stripe %d %s: %s", e.Status, e.Type, e.Message)
}

// do sends a form-encoded request and decodes the JSON reply into out.
// idemKey, if set, makes Stripe treat retries of the same call as one.
func (c *Client) do(ctx context.Context, method, path string, form url.Values, idemKey string, out any) error {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, body)
	if err != nil {
		return err
	}
	req.SetBasicAuth(c.Key, "")
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if idemKey != "" {
		req.Header.Set("Idempotency-Key", idemKey)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("stripe %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		var wrap struct {
			Error *Error `json:"error"`
		}
		if json.Unmarshal(data, &wrap) == nil && wrap.Error != nil {
			wrap.Error.Status = resp.StatusCode
			return wrap.Error
		}
		return &Error{Status: resp.StatusCode, Message: string(data)}
	}
	return json.Unmarshal(data, out)
}

// CreateCustomer creates a Stripe customer for a workspace. The workspace
// ID is kept in the customer's metadata and in the idempotency key, so a
// retried call does not create a second customer.
func (c *Client) CreateCustomer(ctx context.Context, workspaceID int, email, name string) (string, error) {
	form := url.Values{
		"email":                  {email},
		"name":                   {name},
		"metadata[workspace_id]": {strconv.Itoa(workspaceID)},
	}
	var out struct {
		ID string `json:"id"`
	}
	err := c.do(ctx, http.MethodPost, "/v1/customers", form, "customer-ws-"+strconv.Itoa(workspaceID), &out)
	return out.ID, err
}

// CheckoutParams describe a subscription checkout page.
type CheckoutParams struct {
	CustomerID     string
	PriceID        string
	Quantity       int // units of the price, e.g. locations; 0 means 1
	WorkspaceID    int
	SuccessURL     string
	CancelURL      string
	ExpiresAt      time.Time
	IdempotencyKey string
}

// CreateCheckoutSession returns the URL of a Stripe-hosted page where the
// customer subscribes to PriceID.
func (c *Client) CreateCheckoutSession(ctx context.Context, p CheckoutParams) (string, error) {
	ws := strconv.Itoa(p.WorkspaceID)
	qty := max(1, p.Quantity)
	form := url.Values{
		"mode":                    {"subscription"},
		"customer":                {p.CustomerID},
		"line_items[0][price]":    {p.PriceID},
		"line_items[0][quantity]": {strconv.Itoa(qty)},
		"client_reference_id":     {ws},
		"subscription_data[metadata][workspace_id]": {ws},
		"success_url":           {p.SuccessURL},
		"cancel_url":            {p.CancelURL},
		"allow_promotion_codes": {"true"},
	}
	if !p.ExpiresAt.IsZero() {
		form.Set("expires_at", strconv.FormatInt(p.ExpiresAt.Unix(), 10))
	}
	var out struct {
		URL string `json:"url"`
	}
	if err := c.do(ctx, http.MethodPost, "/v1/checkout/sessions", form, p.IdempotencyKey, &out); err != nil {
		return "", err
	}
	if out.URL == "" {
		return "", errors.New("stripe checkout: no url returned")
	}
	return out.URL, nil
}

// CreatePortalSession returns the URL of Stripe's billing portal, where
// the customer updates their card, sees invoices or cancels.
func (c *Client) CreatePortalSession(ctx context.Context, customerID, returnURL string) (string, error) {
	form := url.Values{"customer": {customerID}, "return_url": {returnURL}}
	var out struct {
		URL string `json:"url"`
	}
	if err := c.do(ctx, http.MethodPost, "/v1/billing_portal/sessions", form, "", &out); err != nil {
		return "", err
	}
	if out.URL == "" {
		return "", errors.New("stripe portal: no url returned")
	}
	return out.URL, nil
}

// Subscription is the part of a Stripe subscription the app uses.
type Subscription struct {
	ID       string `json:"id"`
	Customer string `json:"customer"`
	Status   string `json:"status"`
	TrialEnd int64  `json:"trial_end"`
	Metadata struct {
		WorkspaceID string `json:"workspace_id"`
	} `json:"metadata"`
	Items struct {
		Data    []SubscriptionItem `json:"data"`
		HasMore bool               `json:"has_more"`
	} `json:"items"`
}

// Price is the part of a Stripe price used to check the recurring charge.
type Price struct {
	ID                string           `json:"id"`
	Active            bool             `json:"active"`
	Currency          string           `json:"currency"`
	UnitAmount        int              `json:"unit_amount"`
	BillingScheme     string           `json:"billing_scheme"`
	TransformQuantity *struct{}        `json:"transform_quantity"`
	Recurring         *PriceRecurrence `json:"recurring"`
}

type PriceRecurrence struct {
	Interval      string `json:"interval"`
	IntervalCount int    `json:"interval_count"`
	UsageType     string `json:"usage_type"`
}

// GetPrice loads the configured price from Stripe before starting checkout.
func (c *Client) GetPrice(ctx context.Context, id string) (Price, error) {
	var out Price
	err := c.do(ctx, http.MethodGet, "/v1/prices/"+url.PathEscape(id), nil, "", &out)
	return out, err
}

// SubscriptionItem is one price on a subscription.
type SubscriptionItem struct {
	Quantity int   `json:"quantity"`
	Price    Price `json:"price"`
}

// GetSubscription fetches a subscription's current state.
func (c *Client) GetSubscription(ctx context.Context, id string) (Subscription, error) {
	var out Subscription
	err := c.do(ctx, http.MethodGet, "/v1/subscriptions/"+url.PathEscape(id), nil, "", &out)
	return out, err
}

// HasOpenSubscription also checks Stripe when the local webhook is delayed.
func (c *Client) HasOpenSubscription(ctx context.Context, customerID string) (bool, error) {
	query := url.Values{"customer": {customerID}, "status": {"all"}, "limit": {"100"}}
	for {
		var page struct {
			Data    []Subscription `json:"data"`
			HasMore bool           `json:"has_more"`
		}
		if err := c.do(ctx, http.MethodGet, "/v1/subscriptions?"+query.Encode(), nil, "", &page); err != nil {
			return false, err
		}
		for _, sub := range page.Data {
			if sub.Status != "canceled" && sub.Status != "incomplete_expired" {
				return true, nil
			}
		}
		if !page.HasMore {
			return false, nil
		}
		if len(page.Data) == 0 || page.Data[len(page.Data)-1].ID == "" || page.Data[len(page.Data)-1].ID == query.Get("starting_after") {
			return false, errors.New("stripe subscriptions: invalid page cursor")
		}
		query.Set("starting_after", page.Data[len(page.Data)-1].ID)
	}
}

// Event is a webhook event from Stripe.
type Event struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	Data struct {
		Object json.RawMessage `json:"object"`
	} `json:"data"`
}

// ErrBadSignature is returned for a webhook that Stripe did not sign, or
// that is too old (a possible replay).
var ErrBadSignature = errors.New("invalid stripe signature")

// SignatureTolerance is how old a signed webhook may be.
const SignatureTolerance = 5 * time.Minute

// VerifyEvent checks the Stripe-Signature header against the raw request
// body and returns the event. See https://docs.stripe.com/webhooks#verify-manually
func VerifyEvent(payload []byte, header, secret string, now time.Time) (Event, error) {
	if strings.TrimSpace(secret) == "" {
		return Event{}, ErrBadSignature
	}
	var ts int64
	var seenTimestamp bool
	var sigs []string
	for _, part := range strings.Split(header, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			continue
		}
		switch k {
		case "t":
			if seenTimestamp {
				return Event{}, ErrBadSignature
			}
			seenTimestamp = true
			var err error
			ts, err = strconv.ParseInt(v, 10, 64)
			if err != nil {
				return Event{}, ErrBadSignature
			}
		case "v1":
			sigs = append(sigs, v)
		}
	}
	if ts == 0 || len(sigs) == 0 {
		return Event{}, ErrBadSignature
	}
	if age := now.Sub(time.Unix(ts, 0)); age > SignatureTolerance || age < -SignatureTolerance {
		return Event{}, ErrBadSignature
	}

	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(strconv.FormatInt(ts, 10) + "."))
	mac.Write(payload)
	want := mac.Sum(nil)

	for _, s := range sigs {
		got, err := hex.DecodeString(s)
		if err == nil && hmac.Equal(got, want) {
			var ev Event
			if err := json.Unmarshal(payload, &ev); err != nil {
				return Event{}, fmt.Errorf("decode event: %w", err)
			}
			if strings.TrimSpace(ev.ID) == "" || strings.TrimSpace(ev.Type) == "" {
				return Event{}, ErrBadSignature
			}
			return ev, nil
		}
	}
	return Event{}, ErrBadSignature
}

// Sign makes a Stripe-Signature header for payload. Used by tests and by
// local tools that replay webhooks.
func Sign(payload []byte, secret string, at time.Time) string {
	ts := strconv.FormatInt(at.Unix(), 10)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(ts + "."))
	mac.Write(payload)
	return "t=" + ts + ",v1=" + hex.EncodeToString(mac.Sum(nil))
}
