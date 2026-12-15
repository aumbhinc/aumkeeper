package main

import (
	"testing"

	"aumkeeper/internal/repository"
)

// Staging takes no real payments (#612): a live Stripe key leaves checkout
// off there, while a test-mode key works and production is unchanged.
func TestStagingRefusesLiveStripeKey(t *testing.T) {
	t.Setenv("STRIPE_PRICE_ID", "price_test")
	t.Setenv("STRIPE_WEBHOOK_SECRET", "whsec_test")
	t.Setenv("BASE_URL", "https://staging.example.test")
	for _, c := range []struct {
		env, key string
		enabled  bool
	}{
		{"staging", "sk_live_123", false},
		{"staging", "sk_test_123", true},
		{"", "sk_live_123", true},
	} {
		t.Setenv("APP_ENV", c.env)
		t.Setenv("STRIPE_SECRET_KEY", c.key)
		if got := newBillingService(repository.New(nil)).Enabled(); got != c.enabled {
			t.Errorf("APP_ENV=%q key=%s: checkout enabled %v, want %v", c.env, c.key[:8], got, c.enabled)
		}
	}
}
