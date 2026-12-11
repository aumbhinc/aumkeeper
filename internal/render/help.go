package render

import (
	"fmt"

	"aumkeeper/internal/domain"
)

// HelpView is the public help page (/help).
type HelpView struct {
	FAQs []HelpFAQ
}

// HelpFAQ is one question. Link, if set, goes where the answer is done.
type HelpFAQ struct {
	ID, Question, Answer string
	LinkLabel, LinkHref  string
}

// Help returns the help page's questions: the ten new businesses ask most,
// in the order they meet them. Prices and the trial length come from the
// plans themselves, so the page can't drift from billing.
func Help() HelpView {
	trialDays := int(domain.TrialLength.Hours() / 24)
	price := func(key string) string {
		p, _ := domain.PlanByKey(key)
		return fmt.Sprintf("%s a %s", USD(domain.Dollars(int64(p.Rate.UnitCents))), p.Rate.Interval)
	}
	view := HelpView{FAQs: []HelpFAQ{
		{ID: "sign-in", Question: "How do I sign in?",
			Answer: "Enter your email on the home page and we send you a sign-in link. There's no password to remember. If the email doesn't arrive in a few minutes, check your spam folder or ask for a new link."},
		{ID: "trial", Question: "How does the free trial work?",
			Answer:    fmt.Sprintf("You get %d days with every feature, and no card is needed to start. When the trial ends nothing is deleted: you can still view everything, and saving pauses until you choose a plan.", trialDays),
			LinkLabel: "See plans", LinkHref: "/billing"},
		{ID: "price", Question: "What does it cost?",
			Answer: fmt.Sprintf("Standard includes product, order, customer, and staff management, including task issues and progress. Your first %d months are one payment: %s if you order within %d days of signing up, or %s after that. From the second year, Standard is %s. Specialist, with a dedicated product specialist on site, is coming soon.",
				domain.LaunchOfferMonths, USD(domain.Dollars(domain.SignupFeeCents)), int(domain.SignupPriceWindow.Hours()/24),
				USD(domain.Dollars(domain.FirstYearFeeCents)), price(domain.PlanStandard)),
			LinkLabel: "Pricing", LinkHref: "/#pricing"},
		{ID: "pay-in-person", Question: "Can I pay in person instead of by card?",
			Answer:    "Yes. On the Billing page, choose to pay in person and leave your contact details. We'll get in touch, and your plan starts as soon as the payment is recorded.",
			LinkLabel: "Billing", LinkHref: "/billing"},
		{ID: "staff", Question: "How do I add staff and track their hours?",
			Answer:    "Add each person on the Staff page with their role and pay rate. They clock in and out on the Timeclock, and their hours add up on the Timesheet and in Payroll prep.",
			LinkLabel: "Add staff", LinkHref: "/addstaff"},
		{ID: "team", Question: "How do I give a manager or partner their own sign-in?",
			Answer:    "Invite them by email on the Team page. Owners and admins can manage everything; members see the team side but not sales or money. You can also remove someone there when they leave.",
			LinkLabel: "Team", LinkHref: "/team"},
		{ID: "orders", Question: "How do I take an order and send an invoice?",
			Answer:    "Tap New Order, pick the customer and products, and place it. Stock comes off right away. Open the order and choose Create invoice to get a PDF you can send. Invoices can be paid in parts, by any method.",
			LinkLabel: "New order", LinkHref: "/addorder"},
		{ID: "phone", Question: "Does it work on my phone?",
			Answer: "Yes. AumKeeper runs in your phone's browser, with nothing to install. Add it to your home screen for one-tap access, and sign in on each device with the same email."},
		{ID: "cancel", Question: "How do I change or cancel my plan?",
			Answer:    "If you pay by card, open Billing and choose Manage billing to update your card or cancel. In-person plans simply run until the end of the period you paid for. To switch plans, write to us and we'll take care of it.",
			LinkLabel: "Billing", LinkHref: "/billing"},
		{ID: "data", Question: "Who can see my business's data?",
			Answer: "Only the people you invite to your business. Connections to AumKeeper are encrypted. The staff form omits Social Security numbers. If you'd like a copy of your data, write to us."},
	}}
	if domain.EarlyAccess {
		return earlyAccessHelp(view)
	}
	return view
}

// earlyAccessHelp replaces the trial and payment questions while AumKeeper
// is free.
func earlyAccessHelp(view HelpView) HelpView {
	faqs := make([]HelpFAQ, 0, len(view.FAQs))
	for _, f := range view.FAQs {
		switch f.ID {
		case "pay-in-person":
			continue
		case "trial":
			f.Question, f.Answer = "What is early access?", "Every feature is unlocked and no card is needed. We'll email you before any pricing starts."
		case "price":
			f.Answer = "Nothing during early access. You won't be charged unless you choose a plan."
		case "cancel":
			f.Question, f.Answer = "How do I leave AumKeeper?", "There is nothing to cancel while it's free. Owners can export their records and delete the business from Your Data."
		}
		faqs = append(faqs, f)
	}
	view.FAQs = faqs
	return view
}
