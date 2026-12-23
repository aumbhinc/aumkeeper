// Package aumai is Aum AI's first slice (#1201, #1199): it turns the
// Customer Success Command Center's verified obstacles (#1195) into
// deduplicated incidents, says who has to act (engineering, the founder or
// the business owner), keeps two-minute checkpoints on critical incidents
// while they are active, and closes an incident only when the business's own
// records show the problem has cleared.
//
// Rules, from the founder orders:
//   - Detection reads only the business's own records. No AI model is called
//     and nothing is sent to customers or posted anywhere.
//   - An incident stores the workspace id, a code and counts. Names, emails,
//     phone numbers and order contents never enter an incident, a log line or
//     an issue draft.
//   - The founder can acknowledge an incident or close it as an exception.
//     Only the detector can mark it verified, by no longer seeing the problem.
package aumai

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"aumkeeper/internal/success"
)

// Code names one kind of verified friction.
type Code string

const (
	// OrdersWaiting: a buyer's online order has been open over 24 hours.
	OrdersWaiting Code = "orders_waiting"
	// NobodyCanOrder: products are online but none offers pickup, delivery
	// or shipping, so no buyer can complete an order.
	NobodyCanOrder Code = "nobody_can_order"
	// PlanPastDue: the business's paid plan is overdue.
	PlanPastDue Code = "plan_past_due"
	// NoProgress: no progress for 72 hours before reaching a paid plan.
	NoProgress Code = "no_progress"
	// StoreEmpty: the store is on with nothing for sale.
	StoreEmpty Code = "store_empty"
)

// Severity orders incidents for the founder.
type Severity string

const (
	Critical Severity = "critical"
	High     Severity = "high"
	Routine  Severity = "routine"
)

func (s Severity) rank() int {
	switch s {
	case Critical:
		return 0
	case High:
		return 1
	}
	return 2
}

// Owner is who has to act next.
type Owner string

const (
	Engineering Owner = "engineering" // a defect or product gap: file an issue
	Founder     Owner = "founder"     // needs founder authority
	Customer    Owner = "customer"    // the business owner acts in the app
)

// Rule is what Aum AI knows about one code.
type Rule struct {
	Code     Code
	Severity Severity
	Owner    Owner
	Problem  string // what is wrong, in plain words
	Impact   string // why it matters to the business
	// Action is the exact minimum next action, for Owner.
	Action string
	// Recommend is Aum AI's recommended decision, and Risk the trade-off.
	Recommend string
	Risk      string
	// Clears says what the records must show for the incident to be
	// verified as resolved.
	Clears string
}

var rules = map[Code]Rule{
	OrdersWaiting: {
		Code: OrdersWaiting, Severity: Critical, Owner: Customer,
		Problem:   "Online orders have waited more than 24 hours",
		Impact:    "Buyers are waiting; unanswered orders lose the sale and the buyer's trust",
		Action:    "The owner accepts and fulfills, or cancels, each waiting order",
		Recommend: "Founder approves a call to the owner today if the orders are still waiting",
		Risk:      "Contacting the owner needs founder authorization; waiting longer risks cancellations",
		Clears:    "No online order open longer than 24 hours",
	},
	NobodyCanOrder: {
		Code: NobodyCanOrder, Severity: High, Owner: Engineering,
		Problem:   "Products are online but none offers pickup, delivery or shipping",
		Impact:    "No buyer can complete an order, so the store cannot make a sale",
		Action:    "Engineering ships a way to order for this kind of business (service inquiry path, #1192 WP06), or the owner turns on pickup",
		Recommend: "Treat as a product gap for service businesses, not owner error",
		Risk:      "Turning on pickup for a service the business cannot hand over would mislead buyers",
		Clears:    "At least one online product can be ordered",
	},
	PlanPastDue: {
		Code: PlanPastDue, Severity: High, Owner: Founder,
		Problem:   "The paid plan is overdue",
		Impact:    "The business may lose paid features; revenue is at risk",
		Action:    "Founder decides: contact the owner about payment, extend, or let the plan lapse",
		Recommend: "Contact the owner before the 14-day grace period ends",
		Risk:      "A financial decision; Aum AI takes no billing action",
		Clears:    "Plan is no longer past due",
	},
	NoProgress: {
		Code: NoProgress, Severity: High, Owner: Founder,
		Problem:   "No progress for 72 hours or more",
		Impact:    "The owner may be stuck and about to give up",
		Action:    "Founder approves a check-in with the owner, or closes this as not needed",
		Recommend: "Approve a short check-in about the obstacle shown",
		Risk:      "Outreach needs founder authorization and the owner's consent to be contacted",
		Clears:    "The business makes progress again",
	},
	StoreEmpty: {
		Code: StoreEmpty, Severity: Routine, Owner: Customer,
		Problem:   "The store is on but has nothing for sale",
		Impact:    "Visitors find an empty store",
		Action:    "The owner puts one priced product online",
		Recommend: "Show the owner the one-step publish on their next visit",
		Risk:      "None",
		Clears:    "A priced product is online, or the store is off",
	},
}

// RuleFor returns the rule for a code. Unknown codes get a safe placeholder.
func RuleFor(c Code) Rule {
	if r, ok := rules[c]; ok {
		return r
	}
	return Rule{Code: c, Severity: Routine, Owner: Engineering, Problem: "Unrecognized incident " + string(c)}
}

// Finding is one verified problem at one business, now.
type Finding struct {
	WorkspaceID int64
	Code        Code
	Evidence    map[string]int // counts only
}

// Detect lists the verified problems among the businesses. Unclaimed
// prepared workspaces are skipped: nobody owns them yet.
func Detect(list []success.Customer) []Finding {
	var out []Finding
	for _, c := range list {
		if c.Stage == success.Prepared {
			continue
		}
		add := func(code Code, ev map[string]int) {
			if ev == nil {
				ev = map[string]int{}
			}
			ev["stage"] = int(c.Stage)
			out = append(out, Finding{WorkspaceID: c.WorkspaceID, Code: code, Evidence: ev})
		}
		if c.OrdersWaiting > 0 {
			add(OrdersWaiting, map[string]int{"orders_waiting": c.OrdersWaiting})
		}
		// Quote items are a way to reach the business (#1195).
		if c.PublishedCount > 0 && c.OrderableCount == 0 && c.InquiryCount == 0 {
			add(NobodyCanOrder, map[string]int{"published": c.PublishedCount, "orderable": 0})
		}
		if c.PlanPastDue {
			add(PlanPastDue, nil)
		}
		if c.Stalled && c.Idle >= success.EscalateAfter {
			add(NoProgress, map[string]int{"idle_hours": int(c.Idle.Hours())})
		}
		if c.StoreEnabled && c.PublishedCount == 0 {
			add(StoreEmpty, nil)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := RuleFor(out[i].Code), RuleFor(out[j].Code)
		if a.Severity != b.Severity {
			return a.Severity.rank() < b.Severity.rank()
		}
		return out[i].WorkspaceID < out[j].WorkspaceID
	})
	return out
}

// CheckpointEvery is how often a critical incident gets a status checkpoint
// while active: every two minutes for the first hour, then every 15 minutes
// so a long incident does not become noise.
func CheckpointEvery(open time.Duration) time.Duration {
	if open < time.Hour {
		return 2 * time.Minute
	}
	return 15 * time.Minute
}

// IssueDraft is a sanitized GitHub issue for an engineering incident.
type IssueDraft struct {
	Title string
	Body  string
}

// Draft builds the issue for an incident, for a public repository. It names
// neither the business nor its id: only the incident number, which the
// founder looks up in the Action Required inbox (review of #1203), plus
// codes and counts.
func Draft(incidentID int64, code Code, evidence map[string]int, detected time.Time) IssueDraft {
	r := RuleFor(code)
	var b strings.Builder
	fmt.Fprintf(&b, "**Detected by Aum AI (#1201)** at %s: incident %d in the Action Required inbox (/admin/success), which names the business. Sanitized: no business, names, contact details or order contents.\n\n",
		detected.UTC().Format(time.RFC3339), incidentID)
	fmt.Fprintf(&b, "**Problem:** %s.\n\n**Impact:** %s.\n\n**Evidence (counts from the business's records):**\n", r.Problem, r.Impact)
	keys := make([]string, 0, len(evidence))
	for k := range evidence {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if k == "stage" {
			fmt.Fprintf(&b, "- stage: %s\n", success.Stage(evidence[k]).Label())
			continue
		}
		fmt.Fprintf(&b, "- %s: %d\n", k, evidence[k])
	}
	fmt.Fprintf(&b, "\n**Minimum action:** %s.\n\n**Done when (verified by Aum AI from the records):** %s.\n\n", r.Action, r.Clears)
	b.WriteString("Governance: claim per AGENTS.md; independent review, green CI and the #776 LOCK apply. Close only after Aum AI shows the incident as verified cleared.\n")
	return IssueDraft{
		Title: fmt.Sprintf("[Aum AI] %s (incident %d)", r.Problem, incidentID),
		Body:  b.String(),
	}
}
