package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"aumkeeper/internal/billing"
	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	mailer "aumkeeper/internal/mail"
	"aumkeeper/internal/repository"
)

// StripeAPI is the part of the Stripe client BillingService uses; tests
// use a fake.
type StripeAPI interface {
	CreateCustomer(ctx context.Context, workspaceID int, email, name string) (string, error)
	CreateCheckoutSession(ctx context.Context, p billing.CheckoutParams) (string, error)
	CreatePortalSession(ctx context.Context, customerID, returnURL string) (string, error)
	GetPrice(ctx context.Context, id string) (billing.Price, error)
	GetSubscription(ctx context.Context, id string) (billing.Subscription, error)
	HasOpenSubscription(ctx context.Context, customerID string) (bool, error)
}

// BillingConfig is the Stripe setup, from the environment.
type BillingConfig struct {
	PriceID           string // the Standard plan's Stripe price (price_...)
	SpecialistPriceID string // the Specialist plan's per-location price
	WebhookSecret     string // whsec_...
	BaseURL           string // this app's public origin, for return links

	// SalesEmail gets an email for each in-person order ("" for none).
	SalesEmail string
	// AdminEmails may see and activate in-person orders from every
	// workspace: AumKeeper's own staff, not customers.
	AdminEmails []string
}

var (
	// ErrBillingDisabled is returned when Stripe is not configured.
	ErrBillingDisabled = errors.New("billing is not set up")
	// ErrAlreadySubscribed is returned when starting checkout for a
	// workspace that already pays; manage it in the portal instead.
	ErrAlreadySubscribed = errors.New("already subscribed")
	// ErrNoBillingAccount is returned for the portal before checkout.
	ErrNoBillingAccount = errors.New("no billing account yet")
	// ErrPlanUnavailable is returned for card checkout of a plan whose
	// Stripe price is not configured.
	ErrPlanUnavailable = errors.New("this plan can't be paid online yet")
	// ErrCheckoutReview means the checkout form didn't confirm these terms.
	ErrCheckoutReview  = errors.New("review the current checkout total")
	ErrCheckoutPending = errors.New("a different card checkout is already open")
	// ErrOrderPending is returned when a workspace already has an open
	// in-person order.
	ErrOrderPending = errors.New("you already have an order waiting")
	// ErrOrderNotFound is returned for an order that is not open.
	ErrOrderNotFound = errors.New("order not found")
	// ErrOrderPaid: the order holds money, so it must be refunded before it
	// can be cancelled (#938).
	ErrOrderPaid = errors.New("order has recorded payments")
)

// OrderErrors maps order form fields to messages.
type OrderErrors map[string]string

func (e OrderErrors) Error() string { return "the order is not valid" }

// BillingService connects workspaces to Stripe subscriptions.
type BillingService struct {
	repo     repository.SubscriptionRepository
	payments repository.PlanPaymentRepository // nil: payments can't be recorded
	stripe   StripeAPI                        // nil: billing disabled
	mail     mailer.Mailer
	cfg      BillingConfig
	now      func() time.Time
}

func NewBillingService(repo repository.SubscriptionRepository, stripe StripeAPI, cfg BillingConfig) *BillingService {
	cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")
	var admins []string
	for _, e := range cfg.AdminEmails {
		if e = strings.ToLower(strings.TrimSpace(e)); e != "" {
			admins = append(admins, e)
		}
	}
	cfg.AdminEmails = admins
	return &BillingService{repo: repo, stripe: stripe, cfg: cfg, now: time.Now}
}

// WithMailer sends in-person orders to cfg.SalesEmail through m.
func (s *BillingService) WithMailer(m mailer.Mailer) *BillingService {
	s.mail = m
	return s
}

// Enabled reports whether card checkout can be used (for Standard).
func (s *BillingService) Enabled() bool {
	return s.CardEnabled(domain.PlanStandard)
}

// CardEnabled reports whether a plan can be paid by card online.
func (s *BillingService) CardEnabled(plan string) bool {
	return s.checkoutConfigured() && s.priceFor(plan) != ""
}

// checkoutConfigured prevents accepting payments without a webhook receiver configured.
func (s *BillingService) checkoutConfigured() bool {
	return s != nil && s.stripe != nil && strings.TrimSpace(s.cfg.BaseURL) != "" && strings.TrimSpace(s.cfg.WebhookSecret) != ""
}

func (s *BillingService) priceFor(plan string) string {
	switch plan {
	case domain.PlanStandard:
		return s.cfg.PriceID
	case domain.PlanSpecialist:
		return s.cfg.SpecialistPriceID
	}
	return ""
}

// recurringRate accepts flat USD prices for one week or month. Archived
// prices still describe existing subscriptions, but cannot take new orders.
func recurringRate(p billing.Price) (domain.BillingRate, bool) {
	if p.Currency != "usd" || p.BillingScheme != "per_unit" || p.TransformQuantity != nil ||
		p.UnitAmount <= 0 || p.Recurring == nil || p.Recurring.IntervalCount != 1 || p.Recurring.UsageType != "licensed" {
		return domain.BillingRate{}, false
	}
	interval := domain.BillingInterval(p.Recurring.Interval)
	if interval != domain.BillingMonth && interval != domain.BillingWeek {
		return domain.BillingRate{}, false
	}
	return domain.BillingRate{UnitCents: p.UnitAmount, Interval: interval}, true
}

// IsAdmin reports whether email belongs to AumKeeper staff who may
// activate in-person orders.
func (s *BillingService) IsAdmin(email string) bool {
	if s == nil {
		return false
	}
	email = strings.ToLower(strings.TrimSpace(email))
	for _, a := range s.cfg.AdminEmails {
		if email != "" && a == email {
			return true
		}
	}
	return false
}

// SalesEmail is the address that gets an email for each in-person order, or
// "" when none is set. Only the platform-admin pricing notice page uses it,
// to say whether one is set and to send its test message.
func (s *BillingService) SalesEmail() string {
	if s == nil {
		return ""
	}
	return strings.TrimSpace(s.cfg.SalesEmail)
}

// AdminCount is how many platform admin addresses are configured.
func (s *BillingService) AdminCount() int {
	if s == nil {
		return 0
	}
	return len(s.cfg.AdminEmails)
}

// checkLocations validates a location count for a plan; Standard is
// always 1.
func checkLocations(plan domain.PlanOption, locations int) (int, bool) {
	if !plan.PerLocation {
		return 1, true
	}
	return locations, locations >= 1 && locations <= domain.MaxLocations
}

// Subscription returns a workspace's subscription.
func (s *BillingService) Subscription(ctx context.Context, workspaceID int) (domain.Subscription, error) {
	return s.repo.Get(ctx, workspaceID)
}

type CheckoutQuote struct {
	Plan      domain.PlanOption
	Locations int
}

// Confirmation ties the review to the price and quantity that were displayed.
func (q CheckoutQuote) Confirmation() string {
	return fmt.Sprintf("%s:%d:%d:%s", q.Plan.Key, q.Locations, q.Plan.Rate.UnitCents, q.Plan.Rate.Interval)
}

// CheckoutQuote validates the plan and quantity for both review and checkout.
func (s *BillingService) CheckoutQuote(planKey string, locations int) (CheckoutQuote, error) {
	if !s.checkoutConfigured() {
		return CheckoutQuote{}, ErrBillingDisabled
	}
	plan, ok := domain.PlanByKey(planKey)
	if !ok || !plan.Available() {
		return CheckoutQuote{}, ErrInvalidInput
	}
	if locations, ok = checkLocations(plan, locations); !ok {
		return CheckoutQuote{}, OrderErrors{"locations": fmt.Sprintf("Enter 1 to %d locations.", domain.MaxLocations)}
	}
	if s.priceFor(plan.Key) == "" {
		return CheckoutQuote{}, ErrPlanUnavailable
	}
	return CheckoutQuote{Plan: plan, Locations: locations}, nil
}

// CheckoutURL returns a Stripe checkout page for the account's workspace.
func (s *BillingService) CheckoutURL(ctx context.Context, acct domain.Account, planKey string, locations int, confirmation string) (string, error) {
	quote, err := s.CheckoutQuote(planKey, locations)
	if err != nil {
		return "", err
	}
	if acct.Workspace == nil {
		return "", ErrNoWorkspace
	}
	ws := acct.Workspace
	sub, err := s.repo.Get(ctx, ws.ID)
	if err != nil && !errors.Is(err, repository.ErrNotFound) {
		return "", err
	}
	if sub.Status == domain.SubActive || sub.Status == domain.SubPastDue || sub.CardSubscriptionOpen() {
		return "", ErrAlreadySubscribed
	}
	if confirmation != quote.Confirmation() {
		return "", ErrCheckoutReview
	}

	plan := quote.Plan
	priceID := s.priceFor(plan.Key)
	price, err := s.stripe.GetPrice(ctx, priceID)
	if err != nil {
		return "", fmt.Errorf("get stripe price: %w", err)
	}
	if rate, ok := recurringRate(price); !ok || !price.Active || price.ID != priceID || rate != plan.Rate {
		return "", ErrPlanUnavailable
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
	open, err := s.stripe.HasOpenSubscription(ctx, customer)
	if err != nil {
		return "", fmt.Errorf("check stripe subscriptions: %w", err)
	}
	if open {
		return "", ErrAlreadySubscribed
	}
	attempt, err := s.repo.ReserveStripeCheckout(ctx, ws.ID, priceID, quote.Locations, s.now())
	switch {
	case errors.Is(err, repository.ErrStripeSubscriptionOpen):
		return "", ErrAlreadySubscribed
	case errors.Is(err, repository.ErrStripeCheckoutPending):
		return "", ErrCheckoutPending
	case err != nil:
		return "", err
	}

	return s.stripe.CreateCheckoutSession(ctx, billing.CheckoutParams{
		CustomerID:     customer,
		PriceID:        priceID,
		Quantity:       quote.Locations,
		WorkspaceID:    ws.ID,
		SuccessURL:     s.cfg.BaseURL + "/billing?msg=thanks",
		CancelURL:      s.cfg.BaseURL + "/billing",
		ExpiresAt:      attempt.ExpiresAt,
		IdempotencyKey: "aumkeeper-checkout-" + customer + "-" + strconv.FormatInt(attempt.ID, 10),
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

	var obj struct {
		ID           string `json:"id"`
		Subscription string `json:"subscription"`
		Customer     string `json:"customer"`
		Mode         string `json:"mode"`
	}
	switch ev.Type {
	case "checkout.session.completed", "customer.subscription.created", "customer.subscription.updated", "customer.subscription.deleted":
	default:
		return nil // not an event we use
	}
	if err := json.Unmarshal(ev.Data.Object, &obj); err != nil {
		return fmt.Errorf("decode %s: %w", ev.Type, err)
	}
	subID := obj.ID
	if ev.Type == "checkout.session.completed" {
		if obj.Mode != "" && obj.Mode != "subscription" {
			return nil // merchant checkout never provisions a SaaS subscription
		}
		subID = obj.Subscription
	}
	if subID == "" {
		return nil
	}

	ctx = domain.WithAuditActor(ctx, domain.AuditActor{Source: "stripe"})
	return s.repo.ProcessStripeEvent(ctx, ev.ID, ev.Type, subID, func(store repository.StripeEventStore) error {
		return s.refreshStripeSubscription(ctx, store, subID, obj.Customer)
	})
}

func (s *BillingService) refreshStripeSubscription(ctx context.Context, store repository.StripeEventStore, subID, eventCustomer string) error {
	// Events can arrive late or out of order, so read the subscription's
	// current state from Stripe instead of trusting the event's copy.
	sub, err := s.stripe.GetSubscription(ctx, subID)
	if err != nil {
		return fmt.Errorf("get stripe subscription %s: %w", subID, err)
	}
	if sub.ID != subID || sub.Customer == "" || (eventCustomer != "" && sub.Customer != eventCustomer) {
		return errors.New("stripe returned an inconsistent subscription identity")
	}
	status := StatusFromStripe(sub.Status)
	if status == "" {
		return nil
	}
	workspaceID, current, err := store.LockCustomer(ctx, sub.Customer)
	if errors.Is(err, repository.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}

	sameSubscription := current.StripeSubscriptionID == sub.ID
	metadataWorkspace := sub.Metadata.WorkspaceID
	if metadataWorkspace != strconv.Itoa(workspaceID) && (metadataWorkspace != "" || !sameSubscription) {
		log.Printf("Stripe subscription ignored: workspace metadata did not match")
		return nil
	}
	if current.PaymentMethod == domain.PayInPerson &&
		(current.Status != domain.SubCanceled || sameSubscription || status == domain.SubCanceled) {
		return nil
	}
	if !sameSubscription && (current.CardSubscriptionOpen() || status == domain.SubCanceled || status == domain.SubPastDue) {
		return nil
	}

	update := domain.Subscription{Status: status, StripeSubscriptionID: sub.ID, Plan: current.Plan,
		Locations: current.Locations, Rate: current.Rate}
	if status == domain.SubCanceled {
		// Terminal events still take effect when an existing price was archived.
		update.Plan = "none"
	} else {
		plan, quantity, rate, ok := s.subscriptionTerms(sub, current, sameSubscription)
		if !ok {
			log.Printf("Stripe subscription ignored: unrecognized price, interval, or quantity for workspace %d", workspaceID)
			return nil
		}
		update.Plan, update.Locations, update.Rate = plan, quantity, rate
	}
	if status == domain.SubTrialing {
		if sub.TrialEnd <= 0 {
			return errors.New("stripe trial is missing its end date")
		}
		update.TrialEndsAt = time.Unix(sub.TrialEnd, 0)
	}
	return store.SaveSubscription(ctx, workspaceID, update)
}

func (s *BillingService) subscriptionTerms(sub billing.Subscription, current domain.Subscription, sameSubscription bool) (string, int, domain.BillingRate, bool) {
	if len(sub.Items.Data) != 1 || sub.Items.HasMore {
		return "", 0, domain.BillingRate{}, false
	}
	item := sub.Items.Data[0]
	rate, ok := recurringRate(item.Price)
	if !ok || item.Price.ID == "" {
		return "", 0, domain.BillingRate{}, false
	}
	for _, plan := range domain.Plans {
		configured := item.Price.ID == s.priceFor(plan.Key) && rate == plan.Rate
		// A previously linked subscription can keep its existing terms, even
		// when its price was archived or a new price ID was configured.
		existing := sameSubscription && current.Plan == plan.Key && current.Rate == rate
		if !configured && !existing {
			continue
		}
		quantity, valid := checkLocations(plan, item.Quantity)
		return plan.Key, quantity, rate, valid && quantity == item.Quantity
	}
	return "", 0, domain.BillingRate{}, false
}

// StatusFromStripe maps a Stripe subscription status to the app's. It
// returns "" for "incomplete": the first payment is still in progress.
func StatusFromStripe(stripeStatus string) string {
	switch stripeStatus {
	case "active":
		return domain.SubActive
	case "trialing":
		return domain.SubTrialing
	case "past_due":
		return domain.SubPastDue
	case "canceled", "unpaid", "incomplete_expired", "paused":
		return domain.SubCanceled
	default: // incomplete or a status the app does not yet recognize
		return ""
	}
}

// OrderInput is the "place an order, pay in person" form.
type OrderInput struct {
	Plan         string
	Locations    int
	ContactName  string
	ContactPhone string
	Notes        string
}

// PlaceOrder records an order for a plan paid in person and tells the
// sales team. Problems with the form are returned as OrderErrors.
func (s *BillingService) PlaceOrder(ctx context.Context, acct domain.Account, in OrderInput) (domain.PlanOrder, error) {
	if acct.Workspace == nil {
		return domain.PlanOrder{}, ErrNoWorkspace
	}
	errs := OrderErrors{}
	plan, ok := domain.PlanByKey(in.Plan)
	switch {
	case !ok:
		errs["plan"] = "Choose a plan."
	case !plan.Available():
		errs["plan"] = plan.Name + " is coming soon. Choose Intelligent for now."
	}
	locations, ok := checkLocations(plan, in.Locations)
	if !ok {
		errs["locations"] = fmt.Sprintf("Enter 1 to %d locations.", domain.MaxLocations)
	}
	name := strings.Join(strings.Fields(in.ContactName), " ")
	phone := strings.TrimSpace(in.ContactPhone)
	notes := strings.TrimSpace(in.Notes)
	switch {
	case name == "":
		errs["contact_name"] = "Enter who we should contact."
	case utf8.RuneCountInString(name) > 120:
		errs["contact_name"] = "Keep the name under 120 characters."
	}
	if utf8.RuneCountInString(phone) > 40 {
		errs["contact_phone"] = "Enter a shorter phone number."
	}
	if utf8.RuneCountInString(notes) > 1000 {
		errs["notes"] = "Keep notes under 1000 characters."
	}
	if len(errs) > 0 {
		return domain.PlanOrder{}, errs
	}

	o, err := s.repo.CreateOrder(ctx, domain.PlanOrder{
		WorkspaceID: acct.Workspace.ID, Plan: plan.Key, Locations: locations, Rate: plan.Rate,
		ContactName: name, ContactPhone: phone, Notes: notes,
		CreatedBy: acct.User.ID, CreatedByEmail: acct.User.Email,
		// The first-year launch offer is retired (founder, 16 Dec 2026, #690):
		// every new order is billed per period from the first one. Orders
		// already placed or paid on the offer keep their terms.
		LaunchOffer: false,
	})
	if errors.Is(err, repository.ErrOrderPending) {
		return domain.PlanOrder{}, ErrOrderPending
	}
	if err != nil {
		return domain.PlanOrder{}, err
	}
	o.WorkspaceName = acct.Workspace.Name
	o.WorkspaceCurrency = acct.Workspace.Currency
	s.notifySales(ctx, o, plan)
	s.sendInvoice(ctx, o, plan)
	return o, nil
}

// InvoiceNumber is the reference on a plan order's invoice, e.g. "AK-000042".
func InvoiceNumber(o domain.PlanOrder) string { return fmt.Sprintf("AK-%06d", o.ID) }

// InvoiceAmountCents is what a plan order's invoice asks for: the
// one-time start fee for a launch offer, otherwise one billing period.
func InvoiceAmountCents(o domain.PlanOrder) int {
	if o.LaunchOffer {
		return o.StartFeeCents
	}
	return o.Rate.TotalCents(o.Locations)
}

// InvoicePeriod says what the invoice pays for, counted from activation.
func InvoicePeriod(o domain.PlanOrder) string {
	if o.LaunchOffer {
		return fmt.Sprintf("the first %d months, starting the day your payment is recorded", domain.LaunchOfferMonths)
	}
	return "1 " + string(o.Rate.Interval) + ", starting the day your payment is recorded"
}

// sendInvoice emails the owner who placed the order an invoice for it.
// Nothing is charged: payment is collected and recorded by our team
// while card billing is paused. Failures are only logged; the order is
// saved and shown on the billing page either way.
func (s *BillingService) sendInvoice(ctx context.Context, o domain.PlanOrder, plan domain.PlanOption) {
	if s.mail == nil || strings.TrimSpace(o.CreatedByEmail) == "" {
		return
	}
	amount := currency.PlatformFor(o.WorkspaceCurrency).Amount(int64(InvoiceAmountCents(o)))
	body := fmt.Sprintf(`Thank you for choosing AumKeeper %s.

Invoice:     %s
Date:        %s
Business:    %s
Plan:        %s
Locations:   %d
Amount due:  %s
Covers:      %s

How to pay: our team will contact %s to collect payment in person.
No card has been charged. Your plan starts as soon as we record
your payment, and you will see it on your billing page:
%s/billing

You can cancel this order on the billing page until it is paid.
Questions? Reply to this email.
`, plan.Name, InvoiceNumber(o), o.CreatedAt.Format("2 Jan 2006"), o.WorkspaceName,
		plan.Name, o.Locations, amount, InvoicePeriod(o), o.ContactName, s.cfg.BaseURL)
	mctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), notifyTimeout)
	defer cancel()
	if err := s.mail.Send(mctx, mailer.Message{
		To:       o.CreatedByEmail,
		Subject:  fmt.Sprintf("Invoice %s: AumKeeper %s, %s due", InvoiceNumber(o), plan.Name, amount),
		Body:     body,
		FromName: "AumKeeper",
		ReplyTo:  s.cfg.SalesEmail,
	}); err != nil {
		log.Printf("❌ plan order %d: invoice email failed: %v", o.ID, err)
	}
}

// LaunchOffer reports the first-year start fee and whether the
// workspace can still claim it.
func (s *BillingService) LaunchOffer(ctx context.Context, workspaceID int) (domain.LaunchOffer, error) {
	return s.repo.LaunchOffer(ctx, workspaceID)
}

// OrderCharge is what to collect for an order, e.g. "$69.00 one-time start
// fee, covers the first 12 months" or "$69.00/month".
func OrderCharge(o domain.PlanOrder) string {
	pm := currency.PlatformFor(o.WorkspaceCurrency)
	if o.LaunchOffer {
		return fmt.Sprintf("%s one-time start fee, covers the first %d months",
			pm.Amount(int64(o.StartFeeCents)), domain.LaunchOfferMonths)
	}
	return pm.Amount(int64(o.Rate.TotalCents(o.Locations))) + "/" + string(o.Rate.Interval)
}

// notifySales emails the sales team about an order. Failures are only
// logged: the order is saved and listed for admins either way.
func (s *BillingService) notifySales(ctx context.Context, o domain.PlanOrder, plan domain.PlanOption) {
	log.Printf("🧾 plan order %d: workspace %d wants %s × %d (pay in person)", o.ID, o.WorkspaceID, plan.Name, o.Locations)
	if s.mail == nil || s.cfg.SalesEmail == "" {
		return
	}
	body := fmt.Sprintf(`New AumKeeper order, to be paid in person.

Business:   %s (workspace %d)
Plan:       %s
Locations:  %d
Collect:    %s
Contact:    %s
Phone:      %s
Signed in:  %s

Notes:
%s

Activate it once paid: %s/admin/billing
`, o.WorkspaceName, o.WorkspaceID, plan.Name, o.Locations, OrderCharge(o),
		o.ContactName, o.ContactPhone, o.CreatedByEmail, o.Notes, s.cfg.BaseURL)
	mctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), notifyTimeout)
	defer cancel()
	if err := s.mail.Send(mctx, mailer.Message{
		To: s.cfg.SalesEmail, Subject: fmt.Sprintf("New order: %s plan for %s", plan.Name, o.WorkspaceName),
		Body: body, ReplyTo: o.CreatedByEmail,
	}); err != nil {
		log.Printf("❌ plan order %d: sales email failed: %v", o.ID, err)
	}
}

// PendingOrder returns the workspace's open order, or nil.
func (s *BillingService) PendingOrder(ctx context.Context, workspaceID int) (*domain.PlanOrder, error) {
	o, err := s.repo.PendingOrder(ctx, workspaceID)
	if errors.Is(err, repository.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &o, nil
}

// CancelOrder cancels the workspace's open order.
func (s *BillingService) CancelOrder(ctx context.Context, workspaceID, orderID int) error {
	err := s.repo.CancelOrder(ctx, workspaceID, orderID)
	switch {
	case errors.Is(err, repository.ErrNotFound):
		return ErrOrderNotFound
	case errors.Is(err, repository.ErrOrderHasPayments):
		return ErrOrderPaid
	}
	return err
}

// AdminOrders lists in-person orders from every workspace for AumKeeper
// staff: open ones first.
func (s *BillingService) AdminOrders(ctx context.Context) ([]domain.PlanOrder, error) {
	return s.repo.Orders(ctx, false, 200)
}

// ActivateOrder records that an order was paid in person for its billing periods and
// puts the workspace on its plan until the paid-through day it returns.
// Only admins may call it (the caller checks IsAdmin).
func (s *BillingService) ActivateOrder(ctx context.Context, admin domain.User, orderID, periods int, interval domain.BillingInterval) (domain.PlanOrder, time.Time, error) {
	if periods < 1 || periods > 24 || (interval != domain.BillingMonth && interval != domain.BillingWeek) {
		return domain.PlanOrder{}, time.Time{}, OrderErrors{"periods": "Enter 1 to 24 billing periods."}
	}
	t := s.now().UTC()
	today := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
	o, through, err := s.repo.ActivateOrder(ctx, orderID, periods, interval, admin.Email, today)
	if errors.Is(err, repository.ErrNotFound) {
		return domain.PlanOrder{}, time.Time{}, ErrOrderNotFound
	}
	if errors.Is(err, repository.ErrPaymentPeriods) {
		return domain.PlanOrder{}, time.Time{}, OrderErrors{"periods": PaymentErrorMessage(string(PayErrPeriods))}
	}
	if err == nil {
		log.Printf("💵 plan order %d activated by %s: workspace %d paid through %s",
			o.ID, admin.Email, o.WorkspaceID, through.Format("2006-01-02"))
		s.sendReceipt(ctx, o, periods, through)
	}
	return o, through, err
}

// ReceiptAmountCents is what was collected for an activated order: the
// start fee for a launch offer, otherwise the periods paid for.
func ReceiptAmountCents(o domain.PlanOrder, periods int) int {
	if o.LaunchOffer {
		return o.StartFeeCents
	}
	return o.Rate.TotalCents(o.Locations) * max(1, periods)
}

// sendReceipt emails the owner who placed the order a receipt once staff
// record its payment. Failures are only logged: the payment is recorded
// either way.
func (s *BillingService) sendReceipt(ctx context.Context, o domain.PlanOrder, periods int, through time.Time) {
	if s.mail == nil || strings.TrimSpace(o.CreatedByEmail) == "" {
		return
	}
	plan, ok := domain.PlanByKey(o.Plan)
	name := o.Plan
	if ok {
		name = plan.Name
	}
	amount := currency.PlatformFor(o.WorkspaceCurrency).Amount(int64(ReceiptAmountCents(o, periods)))
	body := fmt.Sprintf(`Payment received. Thank you.

Invoice:       %s
Business:      %s
Plan:          %s
Locations:     %d
Amount paid:   %s
Active until:  %s (inclusive)

Your plan is active now. See it on your billing page:
%s/billing

Questions? Reply to this email.
`, InvoiceNumber(o), o.WorkspaceName, name, o.Locations, amount,
		through.Format("2 Jan 2006"), s.cfg.BaseURL)
	mctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), notifyTimeout)
	defer cancel()
	if err := s.mail.Send(mctx, mailer.Message{
		To:       o.CreatedByEmail,
		Subject:  fmt.Sprintf("Receipt for %s: %s paid, AumKeeper %s", InvoiceNumber(o), amount, name),
		Body:     body,
		FromName: "AumKeeper",
		ReplyTo:  s.cfg.SalesEmail,
	}); err != nil {
		log.Printf("❌ plan order %d: receipt email failed: %v", o.ID, err)
	}
}
