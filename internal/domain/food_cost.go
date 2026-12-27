package domain

import (
	"fmt"
	"strings"
	"time"
)

// Ways food cost reaches the books (#1540).
const (
	// FoodWhenBought posts each food purchase as a cost on its date.
	FoodWhenBought = "when_bought"
	// FoodOutside leaves it to the accountant, outside AumKeeper.
	FoodOutside = "outside"
)

// FoodAccount is an account an owner can choose for food.
type FoodAccount struct{ Code, Name string }

// FoodCostAccounts are where a food purchase can be recorded as a cost, and
// FoodPayAccounts what it can be paid from. 1131 is the drawer's own clearing
// account: its pay-out already took the cash, so the purchase clears that
// instead of taking it twice.
var (
	FoodCostAccounts = []FoodAccount{{"5110", "Raw material cost"}, {"5100", "Merchandise cost"}}
	FoodPayAccounts  = []FoodAccount{{"1110", "Checking account"}, {"2110", "Credit card"}, {"1130", "Petty cash"}, {"1131", "Register drawer"}}
)

// FoodAccountName is the name of code in list, or "" when it isn't there.
func FoodAccountName(list []FoodAccount, code string) string {
	for _, a := range list {
		if a.Code == code {
			return a.Name
		}
	}
	return ""
}

// FoodCostMethod is one choice an owner made.
type FoodCostMethod struct {
	Method            string // "" when nothing is chosen
	CostCode, PayCode string
	Accountant        string // who approved it
	StartsOn          time.Time
	SetBy             string
	At                time.Time
}

// IsFoodPurchase reports whether e is food bought.
func (e LedgerEntry) IsFoodPurchase() bool {
	return e.Kind == LedgerExpense && strings.EqualFold(strings.TrimSpace(e.Category), FoodCategory)
}

// FoodSpan is when food purchases go into the books, by their own date.
type FoodSpan struct {
	From, Through time.Time // Through is zero while it goes on
	PayCode       string    // usually paid from
}

// FoodSpans works out from a business's choices, newest first, the dates on
// which a food purchase goes into the books, newest first. As for a purchase
// itself, the latest choice that had begun by a date counts.
func FoodSpans(newestFirst []FoodCostMethod) (out []FoodSpan) {
	var end time.Time // the last day not taken by a later choice
	for _, m := range newestFirst {
		if end.IsZero() || !m.StartsOn.After(end) {
			if m.Method == FoodWhenBought {
				out = append(out, FoodSpan{From: m.StartsOn, Through: end, PayCode: m.PayCode})
			}
			end = m.StartsOn.AddDate(0, 0, -1)
		}
	}
	return out
}

// FoodSpanWords says which purchases go into the books, or "" when none do.
func FoodSpanWords(spans []FoodSpan) string {
	const day = "Jan 2, 2006"
	var parts []string
	for _, s := range spans {
		switch {
		case s.Through.IsZero():
			parts = append(parts, s.From.Format(day)+" or later")
		case s.From.Equal(s.Through):
			parts = append(parts, s.From.Format(day))
		default:
			parts = append(parts, s.From.Format(day)+" to "+s.Through.Format(day))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return "Food dated " + strings.Join(parts, ", or ") + " goes into your books. Food with another date doesn't."
}

// FoodCosts are a period's three views of made-to-order food, in cents. They
// are never added together: the estimate, the money paid and the cost in the
// books are three answers about the same food.
type FoodCosts struct {
	Method FoodCostMethod // in force at the period's end
	Sales  int64          // dishes sold, less discounts and returns, before tax
	// Estimate is the owner's own cost of those dishes. NoEstimate counts
	// sale lines without one, which make it too low.
	Estimate   int64
	NoEstimate int
	Bought     int64 // recorded as paid for food
	Posted     int64 // of it, in the double-entry books
	// Purchases that aren't in the books, by what was in force when each was
	// recorded: left to the accountant, or nothing that posts it.
	Outside, Unchosen           int
	OutsideCents, UnchosenCents int64
}

// Any reports whether there is food to talk about.
func (f FoodCosts) Any() bool {
	return f.Sales != 0 || f.Bought != 0 || f.Posted != 0 || f.NoEstimate != 0
}

// BooksGap says in plain words what the books are missing about food in this
// period, or "" when nothing is known to be missing. money writes an amount
// in the business's currency. It never asks for food to be added that the
// accountant already records elsewhere, which would count it twice.
func (f FoodCosts) BooksGap(money func(float64) string) string {
	if !f.Any() {
		return ""
	}
	purchases := func(n int, cents int64) string {
		if n == 1 {
			return "1 food purchase (" + money(Dollars(cents)) + ") isn't in them"
		}
		return fmt.Sprintf("%d food purchases (%s) aren't in them", n, money(Dollars(cents)))
	}
	var out []string
	if f.Unchosen > 0 {
		out = append(out, "Your books are incomplete: "+purchases(f.Unchosen, f.UnchosenCents)+", because you hadn't chosen how to record food when you entered "+
			map[bool]string{true: "it", false: "them"}[f.Unchosen == 1]+". Ask your accountant how to add "+map[bool]string{true: "it", false: "them"}[f.Unchosen == 1]+".")
	}
	switch {
	case f.Outside > 0:
		out = append(out, "Your books here leave food to your accountant: "+purchases(f.Outside, f.OutsideCents)+", because your accountant records that food outside AumKeeper. Don't add it here too.")
	case f.Method.Method == FoodOutside && f.Sales > 0:
		out = append(out, "Your books here are incomplete: from "+f.Method.StartsOn.Format("Jan 2, 2006")+" your accountant records food cost outside AumKeeper.")
	}
	if len(out) == 0 && f.Bought == 0 && f.Sales > 0 {
		if f.Method.Method == "" {
			return "Your books are incomplete: dishes were sold, but the books hold no food cost, and you haven't chosen how to record it. Profit in the books is too high."
		}
		return "Your books may be incomplete: dishes were sold, but no food purchase is recorded for these dates. Profit in the books is too high if you bought any."
	}
	if len(out) > 0 {
		if f.Posted > 0 {
			out = append(out, money(Dollars(f.Posted))+" of food cost is already in your books.")
		}
		if f.Method.Method == "" {
			out = append(out, "You haven't chosen how to record food yet.")
		}
	}
	return strings.Join(out, " ")
}
