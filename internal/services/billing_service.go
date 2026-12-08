package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"aumkeeper/internal/billing"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// StripeAPI is the part of the Stripe client BillingService uses; tests
// use a fake.
type StripeAPI interface {
	CreateCustomer(ctx context.Context, workspaceID int, email, name string) (string, error)
	CreateCheckoutSession(ctx context.Context, p billing.CheckoutParams) (string, error)
	CreatePortalSession(ctx context.Context, customerID, returnURL string) (string, error)
	GetSubscription(ctx context.Context, id string) (billing.Subscription, error)
}

// BillingConfig is the Stripe setup, from the environment.
type BillingConfig struct {
	PriceID       string // the plan's Stripe price (price_...)
	WebhookSecret string // whsec_...
	BaseURL       string // this app's public origin, for return links
}

// PaidPlan is the plan name stored for a paying workspace.
const PaidPlan = "standard"

var (
	// ErrBillingDisabled is returned when Stripe is not configured.
	ErrBillingDisabled = errors.New("billing is not set up")
	// ErrAlreadySubscribed is returned when starting checkout for a
	// workspace that already pays; manage it in the portal instead.
	ErrAlreadySubscribed = errors.New("already subscribed")
	// ErrNoBillingAccount is returned for the portal before checkout.
	ErrNoBillingAccount = errors.New("no billing account yet")
)

// BillingService connects workspaces to Stripe subscriptions.
type BillingService struct {
	repo   repository.SubscriptionRepository
	stripe StripeAPI // nil: billing disabled
	cfg    BillingConfig
	now    func() time.Time
}

func NewBillingService(repo repository.SubscriptionRepository, stripe StripeAPI, cfg BillingConfig) *BillingService {
	cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")
	return &BillingService{repo: repo, stripe: stripe, cfg: cfg, now: time.Now}
}

// Enabled reports whether checkout can be used.
func (s *BillingService) Enabled() bool {
	return s != nil && s.stripe != nil && s.cfg.PriceID != "" && s.cfg.BaseURL != ""
}

// Subscription returns a workspace's subscription.
func (s *BillingService) Subscription(ctx context.Context, workspaceID int) (domain.Subscription, error) {
	return s.repo.Get(ctx, workspaceID)
}

// CheckoutURL returns a Stripe checkout page for the account's workspace,
// creating its Stripe customer first if needed.
func (s *BillingService) CheckoutURL(ctx context.Context, acct domain.Account) (string, error) {
	if !s.Enabled() {
		return "", ErrBillingDisabled
	}
	if acct.Workspace == nil {
		return "", ErrNoWorkspace
	}
	ws := acct.Workspace
	sub, err := s.repo.Get(ctx, ws.ID)
	if err != nil && !errors.Is(err, repository.ErrNotFound) {
		return "", err
	}
	if sub.Status == domain.SubActive || sub.Status == domain.SubPastDue {
		return "", ErrAlreadySubscribed
	}

	customer := sub.StripeCustomerID
	if customer == "" {
		customer, err = s.stripe.CreateCustomer(ctx, ws.ID, acct.User.Email, ws.Name)
		if err != nil {
			return "", fmt.Errorf("create stripe customer: %w", err)
		}
		if err := s.repo.SetStripeCustomer(ctx, ws.ID, customer); err != nil {
			return "", err
		}
	}

	return s.stripe.CreateCheckoutSession(ctx, billing.CheckoutParams{
		CustomerID:  customer,
		PriceID:     s.cfg.PriceID,
		WorkspaceID: ws.ID,
		SuccessURL:  s.cfg.BaseURL + "/billing?msg=thanks",
		CancelURL:   s.cfg.BaseURL + "/billing",
	})
}

// PortalURL returns Stripe's billing portal for the workspace, where the
// owner updates their card, downloads invoices or cancels.
func (s *BillingService) PortalURL(ctx context.Context, workspaceID int) (string, error) {
	if s == nil || s.stripe == nil || s.cfg.BaseURL == "" {
		return "", ErrBillingDisabled
	}
	sub, err := s.repo.Get(ctx, workspaceID)
	if errors.Is(err, repository.ErrNotFound) || (err == nil && sub.StripeCustomerID == "") {
		return "", ErrNoBillingAccount
	}
	if err != nil {
		return "", err
	}
	return s.stripe.CreatePortalSession(ctx, sub.StripeCustomerID, s.cfg.BaseURL+"/billing")
}

// HandleWebhook verifies and applies one Stripe webhook. It returns
// billing.ErrBadSignature for requests Stripe did not sign. Any other
// error means "try again later": Stripe retries the event.
func (s *BillingService) HandleWebhook(ctx context.Context, payload []byte, signature string) error {
	if s == nil || s.stripe == nil || s.cfg.WebhookSecret == "" {
		return ErrBillingDisabled
	}
	ev, err := billing.VerifyEvent(payload, signature, s.cfg.WebhookSecret, s.now())
	if err != nil {
		return err
	}

	fresh, err := s.repo.RecordEvent(ctx, ev.ID, ev.Type)
	if err != nil {
		return err
	}
	if !fresh {
		return nil // already applied
	}
	if err := s.applyEvent(ctx, ev); err != nil {
		// Let Stripe's retry apply it.
		if ferr := s.repo.ForgetEvent(ctx, ev.ID); ferr != nil {
			log.Printf("❌ forget stripe event %s: %v", ev.ID, ferr)
		}
		return err
	}
	return nil
}

func (s *BillingService) applyEvent(ctx context.Context, ev billing.Event) error {
	var obj struct {
		ID           string `json:"id"`
		Subscription string `json:"subscription"`
	}
	if err := json.Unmarshal(ev.Data.Object, &obj); err != nil {
		return fmt.Errorf("decode %s: %w", ev.Type, err)
	}

	var subID string
	switch ev.Type {
	case "checkout.session.completed":
		subID = obj.Subscription
	case "customer.subscription.created",
		"customer.subscription.updated",
		"customer.subscription.deleted":
		subID = obj.ID
	default:
		return nil // not an event we use
	}
	if subID == "" {
		return nil
	}

	// Events can arrive late or out of order, so read the subscription's
	// current state from Stripe instead of trusting the event's copy.
	sub, err := s.stripe.GetSubscription(ctx, subID)
	if err != nil {
		return fmt.Errorf("get stripe subscription %s: %w", subID, err)
	}
	status := StatusFromStripe(sub.Status)
	if status == "" {
		return nil // first payment still in progress; a later event follows
	}
	plan := PaidPlan
	if status == domain.SubCanceled {
		plan = "none"
	}
	ws, err := s.repo.ApplyStripe(ctx, sub.Customer, sub.ID, status, plan)
	if errors.Is(err, repository.ErrNotFound) {
		// Not one of our customers, or an old subscription replaced by a
		// newer one. Nothing to change; retrying would not help.
		log.Printf("⚠️ stripe %s: no workspace changed for customer %s subscription %s", ev.Type, sub.Customer, sub.ID)
		return nil
	}
	if err != nil {
		return err
	}
	log.Printf("💳 workspace %d subscription is now %s (%s)", ws, status, ev.Type)
	return nil
}

// StatusFromStripe maps a Stripe subscription status to the app's. It
// returns "" for "incomplete": the first payment is still in progress.
func StatusFromStripe(stripeStatus string) string {
	switch stripeStatus {
	case "active", "trialing":
		return domain.SubActive
	case "past_due":
		return domain.SubPastDue
	case "incomplete":
		return ""
	default: // canceled, unpaid, incomplete_expired, paused
		return domain.SubCanceled
	}
}
