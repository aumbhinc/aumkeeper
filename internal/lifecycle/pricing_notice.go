package lifecycle

import (
	"fmt"
	"strings"
	"time"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/mail"
)

// DefaultSupportEmail is the support address the Help page lists. The
// pricing notice uses the configured address (SUPPORT_EMAIL) when there is
// one and this one otherwise.
const DefaultSupportEmail = "support@aumkeeper.com"

// PricingNotice is the email that tells an existing business, before any
// pricing starts, when pricing starts (#145, Founder Executive Order 021).
// StartsOn is a calendar date (see domain.PricingStartsOn).
type PricingNotice struct {
	To           string
	BusinessName string
	StartsOn     time.Time
	// Currency is the business's currency code. Prices are US dollars
	// whatever it is; "" reads like a US dollar business.
	Currency string
}

// PricingStartLabel is a date as the notice writes it: "Friday, January 1, 2027".
func PricingStartLabel(d time.Time) string { return d.Format("Monday, January 2, 2006") }

// ComposePricingNotice writes the notice as plain text. Prices come from the
// plan catalog. support is where questions go: when set, replies go there
// too; when empty the notice names DefaultSupportEmail and sets no reply
// address. Specialist is not mentioned because it cannot be ordered.
func ComposePricingNotice(n PricingNotice, support string) mail.Message {
	name, lead := strings.TrimSpace(n.BusinessName), strings.TrimSpace(n.BusinessName)
	if name == "" {
		name, lead = "your business", "Your business"
	}
	support = strings.TrimSpace(support)
	replyTo := support
	if support == "" {
		support = DefaultSupportEmail
	}
	free := domain.FreePlan.Rate
	pm := currency.PlatformFor(n.Currency)
	price := func(r domain.BillingRate) string {
		return fmt.Sprintf("%s a %s", pm.Price(int64(r.UnitCents)), r.Interval)
	}
	intelligent, _ := domain.PlanByKey(domain.PlanStandard)
	date := PricingStartLabel(n.StartsOn)

	var b strings.Builder
	b.WriteString("Hi,\n\n")
	fmt.Fprintf(&b, "%s has used AumKeeper free during early access. We said we would email you before any pricing starts. This is that email.\n\n", lead)
	fmt.Fprintf(&b, "Pricing starts on %s. From that date:\n\n", date)
	fmt.Fprintf(&b, "- Free stays %s, with no time limit. Nothing locks, and your business keeps its records.\n", pm.Price(int64(free.UnitCents)))
	fmt.Fprintf(&b, "- %s is %s. It adds Aum, the assistant, plus automation and remote specialist help on request, with your consent.\n\n", intelligent.Name, price(intelligent.Rate))
	b.WriteString("Nobody is charged unless they choose a plan. AumKeeper holds no card for your business, and nothing is billed automatically.\n\n")
	fmt.Fprintf(&b, "If you do nothing, %s moves to Free on %s. A business still in its included first month of %s moves when that month ends.\n\n", name, date, intelligent.Name)
	fmt.Fprintf(&b, "To keep %s, an owner or admin opens Billing in AumKeeper from %s and places an order. Payment is taken in person, and the plan is turned on after that.\n\n", intelligent.Name, date)
	if replyTo != "" {
		fmt.Fprintf(&b, "Questions? Reply to this email or write to %s.\n", support)
	} else {
		fmt.Fprintf(&b, "Questions? Write to %s.\n", support)
	}
	b.WriteString("\nThe AumKeeper team\n")
	return mail.Message{
		To:      n.To,
		Subject: "AumKeeper pricing starts on " + date,
		Body:    b.String(),
		ReplyTo: replyTo,
	}
}
