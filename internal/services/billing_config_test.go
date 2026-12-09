package services

import (
	"context"
	"errors"
	"testing"

	"aumkeeper/internal/domain"
)

type configOnlyStripe struct {
	StripeAPI
}

func TestCheckoutRequiresWebhookConfiguration(t *testing.T) {
	cfg := BillingConfig{
		PriceID:           "price_standard",
		SpecialistPriceID: "price_specialist",
		BaseURL:           "https://app.example.test",
	}
	svc := NewBillingService(nil, configOnlyStripe{}, cfg)
	if svc.Enabled() || svc.CardEnabled(domain.PlanSpecialist) {
		t.Fatal("checkout enabled without webhook secret")
	}
	if _, err := svc.CheckoutURL(context.Background(), domain.Account{}, domain.PlanStandard, 1, ""); !errors.Is(err, ErrBillingDisabled) {
		t.Fatalf("checkout without webhook secret: %v", err)
	}
	cfg.WebhookSecret = "whsec_test"
	svc = NewBillingService(nil, configOnlyStripe{}, cfg)
	if !svc.Enabled() || !svc.CardEnabled(domain.PlanSpecialist) {
		t.Fatal("configured checkout disabled")
	}
	if svc.CardEnabled("unknown") {
		t.Fatal("unknown plan enabled")
	}
	cfg.WebhookSecret = " "
	if NewBillingService(nil, configOnlyStripe{}, cfg).Enabled() {
		t.Fatal("blank webhook secret accepted")
	}
}
