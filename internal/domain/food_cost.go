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

// FoodCosts are a period's three views of made-to-order food, in cents. They
// are never added together: the estimate, the money paid and the cost in the
// books are three answers about the same food.
type FoodCosts struct {
	Method FoodCostMethod
	Sales  int64 // dishes sold, less discounts and returns, before tax
	// Estimate is the owner's own cost of those dishes. NoEstimate counts
	// sale lines without one, which make it too low.
	Estimate   int64
	NoEstimate int
	Bought     int64 // recorded as paid for food
	Posted     int64 // of it, in the double-entry books
	Unposted   int   // purchases that aren't
}

// Any reports whether there is food to talk about.
func (f FoodCosts) Any() bool {
	return f.Sales != 0 || f.Bought != 0 || f.Posted != 0 || f.NoEstimate != 0
}

// BooksGap says in plain words what the books are missing about food in this
// period, or "" when nothing is known to be missing.
func (f FoodCosts) BooksGap() string {
	money := func(c int64) string { return fmt.Sprintf("$%.2f", float64(c)/100) }
	switch {
	case !f.Any():
		return ""
	case f.Method.Method == "":
		return "Your books are incomplete: they hold no food cost, because you haven't chosen how to record it. Profit in the books is too high until you do."
	case f.Method.Method == FoodOutside:
		return "Your books here are incomplete: your accountant records food cost outside AumKeeper. Profit here is before food cost."
	case f.Unposted == 1:
		return "Your books are incomplete: 1 food purchase (" + money(f.Bought-f.Posted) + ") isn't in them, because it is from before you chose how to record food. Ask your accountant to add it."
	case f.Unposted > 1:
		return fmt.Sprintf("Your books are incomplete: %d food purchases (%s) aren't in them, because they are from before you chose how to record food. Ask your accountant to add them.", f.Unposted, money(f.Bought-f.Posted))
	case f.Bought == 0 && f.Sales > 0:
		return "Your books may be incomplete: dishes were sold, but no food purchase is recorded for these dates. Profit in the books is too high if you bought any."
	}
	return ""
}
