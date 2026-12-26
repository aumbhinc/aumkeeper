// Package lifecycle sends emails tied to where a business is in its
// subscription: a reminder before the free trial ends and a note after it
// has ended (#205). Every app machine runs the same loop; the store makes
// sure each email goes out at most once per business.
package lifecycle

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/mail"
)

// Email kinds, as stored by TrialStore.
const (
	KindTrialEnding = "trial_ending" // a few days before the trial ends
	KindTrialEnded  = "trial_ended"  // the day after it ended
)

// Windows: remind ReminderBefore the end; follow up within FollowUpFor
// after it (so a machine that was down for a day still sends it, but a
// business that ended weeks ago isn't emailed out of the blue).
const (
	ReminderBefore = 3 * 24 * time.Hour
	FollowUpFor    = 7 * 24 * time.Hour
)

// TrialCandidate is a business due one trial email.
type TrialCandidate struct {
	WorkspaceID  int
	BusinessName string
	OwnerEmail   string
	TrialEndsAt  time.Time
	Kind         string
	Activation   domain.Activation
	// Currency is the business's currency code, for labeling the price.
	Currency string
}

// TrialStore finds who is due an email and records what was sent.
type TrialStore interface {
	// DueTrialEmails lists businesses still on a trial (never paid, no
	// pending in-person order) that are due KindTrialEnding or
	// KindTrialEnded at now and haven't been sent it yet.
	DueTrialEmails(ctx context.Context, now time.Time) ([]TrialCandidate, error)
	// ClaimTrialEmail records that kind is being sent to workspaceID. It
	// returns false if it was already claimed (by this or another machine).
	ClaimTrialEmail(ctx context.Context, workspaceID int, kind string) (bool, error)
	// ReleaseTrialEmail forgets a claim whose send failed, so the next run
	// retries it.
	ReleaseTrialEmail(ctx context.Context, workspaceID int, kind string) error
}

// TrialMailer sends the trial emails.
type TrialMailer struct {
	Store   TrialStore
	Mail    mail.Mailer
	BaseURL string // e.g. https://aumkeeper.com
	ReplyTo string // support inbox; "" for none
	// CardPayments is true only when card checkout is actually set up
	// (BillingService.Enabled). With it off the emails offer paying in
	// person only, never a card (#1151; Stripe stays off by founder order).
	CardPayments bool
	Loc          *time.Location
	Now          func() time.Time
}

// Ready reports whether emails can go out: a real mailer and a base URL
// for the links.
func (m *TrialMailer) Ready() bool {
	if m == nil || m.Store == nil || m.Mail == nil || strings.TrimSpace(m.BaseURL) == "" {
		return false
	}
	_, disabled := m.Mail.(mail.Disabled)
	return !disabled
}

// RunOnce sends every email that is due and returns how many went out.
func (m *TrialMailer) RunOnce(ctx context.Context) (int, error) {
	if !m.Ready() {
		return 0, nil
	}
	now := m.now()
	due, err := m.Store.DueTrialEmails(ctx, now)
	if err != nil {
		return 0, fmt.Errorf("find trial emails: %w", err)
	}
	sent := 0
	for _, c := range due {
		// Once ctx ends nothing more is claimed, and the email already
		// claimed is still sent or released (#1514).
		if ctx.Err() != nil {
			break
		}
		claimCtx, cancel := mail.Finish(ctx, mail.ClaimTimeout)
		ok, err := m.Store.ClaimTrialEmail(claimCtx, c.WorkspaceID, c.Kind)
		cancel()
		if err != nil {
			return sent, fmt.Errorf("claim trial email: %w", err)
		}
		if !ok {
			continue // another machine has it
		}
		msg := m.Compose(c, now)
		sendCtx, cancel := mail.Finish(ctx, mail.ScheduledSendTimeout)
		err = m.Mail.Send(sendCtx, msg)
		cancel()
		if err != nil {
			log.Printf("❌ %s email for workspace %d: %v", c.Kind, c.WorkspaceID, err)
			if errors.Is(err, mail.ErrUnconfirmed) {
				continue // it may have gone out: never send it twice
			}
			releaseCtx, cancel := mail.Finish(ctx, mail.ClaimTimeout)
			rerr := m.Store.ReleaseTrialEmail(releaseCtx, c.WorkspaceID, c.Kind)
			cancel()
			if rerr != nil {
				log.Printf("❌ release %s claim for workspace %d: %v", c.Kind, c.WorkspaceID, rerr)
			}
			continue
		}
		log.Printf("📧 %s email sent for workspace %d", c.Kind, c.WorkspaceID)
		sent++
	}
	return sent, nil
}

// Run calls RunOnce after first, then every interval, until ctx ends.
func (m *TrialMailer) Run(ctx context.Context, first, interval time.Duration) {
	if !m.Ready() {
		log.Println("⚠️ Trial emails are off: set SMTP_HOST and BASE_URL")
		return
	}
	timer := time.NewTimer(first)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		runCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		if _, err := m.RunOnce(runCtx); err != nil {
			log.Printf("❌ trial emails: %v", err)
		}
		cancel()
		timer.Reset(interval)
	}
}

func (m *TrialMailer) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

func (m *TrialMailer) loc() *time.Location {
	if m.Loc != nil {
		return m.Loc
	}
	return time.UTC
}

// nextStepPaths links each activation step to where it's done.
var nextStepPaths = [domain.ActivationStepCount]string{
	"/addstaff", "/addtask", "/performance", "/addproduct", "/addorder", "/billing",
}

// Compose writes the email for c. It's plain text: short, specific, and
// one link to act on.
func (m *TrialMailer) Compose(c TrialCandidate, now time.Time) mail.Message {
	base := strings.TrimRight(m.BaseURL, "/")
	name := strings.TrimSpace(c.BusinessName)
	if name == "" {
		name = "your business"
	}
	plan, _ := domain.PlanByKey(domain.PlanStandard)
	price := currency.PlatformFor(c.Currency).Price(int64(plan.Rate.UnitCents))
	end := c.TrialEndsAt.In(m.loc()).Format("Monday, January 2")

	var b strings.Builder
	var subject string
	switch c.Kind {
	case KindTrialEnding:
		subject = "Your AumKeeper trial ends " + whenLeft(c.TrialEndsAt, now, m.loc())
		fmt.Fprintf(&b, "Hi,\n\nThe free AumKeeper trial for %s ends on %s. After that your business stays on Free: everything you do by hand keeps working, and Aum pauses until you choose a plan.\n\n", name, end)
		fmt.Fprintf(&b, "Keep Aum working on your products, orders, customers, and staff: Intelligent is %s a month.\n%s/billing\n\n", price, base)
		if m.CardPayments {
			b.WriteString("You can pay by card, or choose \"pay in person\" on the same page and we'll get in touch.\n")
		} else {
			b.WriteString("Choose \"pay in person\" on the same page and we'll get in touch.\n")
		}
		if i, ok := c.Activation.Next(); ok && i != domain.StepPaid {
			fmt.Fprintf(&b, "\nBefore then, one thing worth trying: %s.\n%s%s\n", strings.ToLower(domain.ActivationNext[i][:1])+domain.ActivationNext[i][1:], base, nextStepPaths[i])
		}
	default: // KindTrialEnded
		subject = "Your AumKeeper trial has ended. Nothing was deleted"
		fmt.Fprintf(&b, "Hi,\n\nThe free AumKeeper trial for %s ended on %s. Everything you added is still there, and your business is now on Free: everything you do by hand keeps working. Aum is paused until you choose a plan.\n\n", name, end)
		fmt.Fprintf(&b, "Pick up where you left off: Intelligent is %s a month.\n%s/billing\n\n", price, base)
		if m.CardPayments {
			b.WriteString("Pay by card, or choose \"pay in person\" and we'll get in touch.\n")
		} else {
			b.WriteString("Choose \"pay in person\" on that page and we'll get in touch.\n")
		}
	}
	if m.ReplyTo != "" {
		b.WriteString("\nQuestions or need more time? Just reply to this email.\n")
	} else {
		fmt.Fprintf(&b, "\nQuestions? Answers and how to reach us: %s/help\n", base)
	}
	b.WriteString("\nThe AumKeeper team\n")
	return mail.Message{To: c.OwnerEmail, Subject: subject, Body: b.String(), ReplyTo: m.ReplyTo}
}

// whenLeft is "tomorrow" or "in N days", counted in calendar days in loc.
func whenLeft(end, now time.Time, loc *time.Location) string {
	day := func(t time.Time) time.Time {
		t = t.In(loc)
		return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc)
	}
	days := int(day(end).Sub(day(now)).Hours()/24 + 0.5)
	switch {
	case days <= 0:
		return "today"
	case days == 1:
		return "tomorrow"
	}
	return fmt.Sprintf("in %d days", days)
}
