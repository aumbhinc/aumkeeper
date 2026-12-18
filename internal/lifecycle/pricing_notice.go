package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/mail"
)

// The pricing notice keeps the promise the site makes during early access:
// "We'll email you before any pricing starts" (#1086, before #1082 ends
// early access). It never goes out on its own: a platform admin sends it
// from /admin/billing, naming the day pricing starts. Each business gets it
// once; every attempt is recorded as delivery evidence.

// PricingNoticeMinDays is the least notice a business gets before pricing
// starts: the founder's 14-day notification period (Executive Order 021).
const PricingNoticeMinDays = 14

// PricingNoticeConfirm is the phrase the admin types to send the notice.
const PricingNoticeConfirm = "send pricing notice"

// PricingNoticeCandidate is a business still owed the notice.
type PricingNoticeCandidate struct {
	WorkspaceID  int
	BusinessName string
	Recipient    string // the person who created the business
}

// PricingNoticeSummary counts where the notice stands.
type PricingNoticeSummary struct {
	Businesses   int        // every business
	Notified     int        // a notice was accepted by the mail server
	Owed         int        // not notified yet and has a recipient
	FailedOnly   int        // of Owed: every attempt so far failed
	NoRecipient  int        // the creator has no email address
	InProgress   int        // an attempt started and never finished (a crash mid-send); check by hand
	LastSentAt   *time.Time // newest accepted notice
	EffectiveOns []string   // distinct announced dates, YYYY-MM-DD
}

// PricingNoticeStore finds who is owed the notice and records attempts.
type PricingNoticeStore interface {
	OwedPricingNotices(ctx context.Context) ([]PricingNoticeCandidate, error)
	// ClaimPricingNotice records an attempt as in progress. It returns
	// false if the business already has a successful or in-progress one.
	ClaimPricingNotice(ctx context.Context, c PricingNoticeCandidate, effectiveOn time.Time, sentBy string) (id int64, ok bool, err error)
	// FinishPricingNotice marks the attempt sent, or failed with sendErr.
	FinishPricingNotice(ctx context.Context, id int64, sendErr error) error
	PricingNoticeSummary(ctx context.Context) (PricingNoticeSummary, error)
}

// Errors the admin sees.
var (
	ErrPricingNoticePhrase = errors.New("type the confirmation phrase exactly")
	ErrPricingNoticeDate   = errors.New("choose the day pricing starts, at least 14 days from today")
	ErrPricingNoticeOff    = errors.New("email is not set up (SMTP_HOST and BASE_URL)")
)

// PricingNotifier composes and sends the notice.
type PricingNotifier struct {
	Store   PricingNoticeStore
	Mail    mail.Mailer
	BaseURL string
	ReplyTo string
	Loc     *time.Location
	Now     func() time.Time
}

// Ready reports whether the notice can go out.
func (n *PricingNotifier) Ready() bool {
	if n == nil || n.Store == nil || n.Mail == nil || strings.TrimSpace(n.BaseURL) == "" {
		return false
	}
	_, disabled := n.Mail.(mail.Disabled)
	return !disabled
}

// ParseEffectiveOn checks the day pricing starts: YYYY-MM-DD, at least
// PricingNoticeMinDays after today in the business time zone.
func (n *PricingNotifier) ParseEffectiveOn(raw string) (time.Time, error) {
	d, err := time.ParseInLocation("2006-01-02", strings.TrimSpace(raw), n.loc())
	if err != nil {
		return time.Time{}, ErrPricingNoticeDate
	}
	if d.Before(n.EarliestEffectiveOn()) {
		return time.Time{}, ErrPricingNoticeDate
	}
	return d, nil
}

// EarliestEffectiveOn is the first day pricing may start if the notice is
// sent now.
func (n *PricingNotifier) EarliestEffectiveOn() time.Time {
	now := n.now().In(n.loc())
	return time.Date(now.Year(), now.Month(), now.Day()+PricingNoticeMinDays, 0, 0, 0, 0, n.loc())
}

// Send emails every business still owed the notice, once each, and returns
// how many the mail server accepted and how many failed. Nothing is sent
// unless confirm is PricingNoticeConfirm and effectiveOn is valid.
func (n *PricingNotifier) Send(ctx context.Context, rawEffectiveOn, confirm, sentBy string) (sent, failed int, err error) {
	if strings.TrimSpace(strings.ToLower(confirm)) != PricingNoticeConfirm {
		return 0, 0, ErrPricingNoticePhrase
	}
	effectiveOn, err := n.ParseEffectiveOn(rawEffectiveOn)
	if err != nil {
		return 0, 0, err
	}
	if !n.Ready() {
		return 0, 0, ErrPricingNoticeOff
	}
	owed, err := n.Store.OwedPricingNotices(ctx)
	if err != nil {
		return 0, 0, fmt.Errorf("find businesses owed the pricing notice: %w", err)
	}
	for _, c := range owed {
		// A cancelled request claims nothing more; what was sent is kept.
		if ctx.Err() != nil {
			return sent, failed, ctx.Err()
		}
		id, ok, err := n.Store.ClaimPricingNotice(ctx, c, effectiveOn, sentBy)
		if err != nil {
			return sent, failed, fmt.Errorf("claim pricing notice: %w", err)
		}
		if !ok {
			continue // already notified, or another send has it
		}
		sendErr := n.Mail.Send(ctx, n.Compose(c, effectiveOn))
		// Record the outcome even if the request was cancelled meanwhile,
		// so the row never stays "sending".
		if err := n.Store.FinishPricingNotice(context.WithoutCancel(ctx), id, sendErr); err != nil {
			return sent, failed, fmt.Errorf("record pricing notice: %w", err)
		}
		if sendErr != nil {
			log.Printf("❌ pricing notice for workspace %d: %v", c.WorkspaceID, sendErr)
			failed++
			continue
		}
		sent++
	}
	log.Printf("📧 pricing notice: %d sent, %d failed (by %s)", sent, failed, sentBy)
	return sent, failed, nil
}

// Compose writes the notice for c. Prices come from the plan catalog.
func (n *PricingNotifier) Compose(c PricingNoticeCandidate, effectiveOn time.Time) mail.Message {
	base := strings.TrimRight(n.BaseURL, "/")
	name := strings.TrimSpace(c.BusinessName)
	if name == "" {
		name = "your business"
	}
	day := effectiveOn.Format("Monday, January 2, 2006")

	var b strings.Builder
	fmt.Fprintf(&b, "Hi,\n\nAumKeeper has been free during early access. As we promised, here is notice before any pricing starts: from %s, AumKeeper has three plans. Nothing is charged unless you choose a paid plan.\n\n", day)
	for _, p := range domain.Catalog() {
		b.WriteString("- " + PlanLine(p) + "\n")
	}
	fmt.Fprintf(&b, "\nIf you don't choose a plan, %s moves to Free on that day, or when its included month of Intelligent ends if that is later. Everything you do by hand keeps working and nothing you added is deleted. Free does not include Aum, automation or remote specialist support.\n\n", name)
	b.WriteString("Paid plans are paid in person for now: choose a plan on your Billing page and we'll get in touch. No card is charged automatically.\n")
	fmt.Fprintf(&b, "%s/billing\n", base)
	if n.ReplyTo != "" {
		b.WriteString("\nQuestions? Just reply to this email.\n")
	} else {
		fmt.Fprintf(&b, "\nQuestions? Answers and how to reach us: %s/help\n", base)
	}
	b.WriteString("\nThe AumKeeper team\n")
	return mail.Message{
		To:      c.Recipient,
		Subject: "AumKeeper pricing starts " + effectiveOn.Format("January 2"),
		Body:    b.String(),
		ReplyTo: n.ReplyTo,
	}
}

// PlanLine describes one catalog plan in a sentence.
func PlanLine(p domain.PlanOption) string {
	if p.Key == domain.PlanFree {
		return "Free: $0, for everything you do by hand."
	}
	if !p.Available() {
		return p.Name + ": coming later."
	}
	price := fmt.Sprintf("$%d", p.Rate.UnitCents/100)
	if p.Rate.UnitCents%100 != 0 {
		price = fmt.Sprintf("$%.2f", float64(p.Rate.UnitCents)/100)
	}
	per := "/" + string(p.Rate.Interval)
	if p.PerLocation {
		per += " per location"
	}
	switch p.Tier {
	case domain.TierIntelligent:
		return p.Name + ": " + price + per + ", with Aum, automation and remote specialist support."
	case domain.TierSpecialist:
		return p.Name + ": " + price + per + ", Intelligent plus a specialist at your business."
	}
	return p.Name + ": " + price + per + "."
}

func (n *PricingNotifier) now() time.Time {
	if n.Now != nil {
		return n.Now()
	}
	return time.Now()
}

func (n *PricingNotifier) loc() *time.Location {
	if n.Loc != nil {
		return n.Loc
	}
	return time.UTC
}
