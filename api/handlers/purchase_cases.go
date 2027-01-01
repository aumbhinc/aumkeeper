package handlers

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"aumkeeper/internal/currency"
	"aumkeeper/internal/repository"
)

// Buying by the case (#1743): on the order and purchase forms a line may say
// how many units are in a case (caseUnits). Its count is then cases and its
// cost the cost of one case, and neither is ever turned into a unit cost to
// be stored.
//
// The release before this one can't read a case size. It refuses a form that
// has one, by the name of its field, so every form and the Ask Aum script send
// the size of every case line as caseUnits.

// parseCase reads how many units are in a case: 1 for single units, which is
// also what a blank field means.
func parseCase(s string) (int, bool) {
	if s = strings.TrimSpace(s); s == "" {
		return 1, true
	}
	n, err := strconv.Atoi(s)
	return n, err == nil && n >= 1 && n <= repository.MaxPackUnits
}

// A purchase and an order name the line of a product that is missing, or not
// an active one of this business.
const (
	lineProductMessage  = "Say which product line %d is, or clear the line."
	lineInactiveMessage = "The product on line %d is not an active product in your catalog."
)

const caseSizeMessage = "Enter how many units are in a case of %s as a whole number from 2 to 100,000, or leave it blank if you count single units."

// caseTotalMessage refuses a line of more units than one delivery can hold.
const caseTotalMessage = "That is too many units of %s on one line. Check how many cases there are and how many units are in a case."

// caseTwiceMessage refuses a product that is on the form by the case and
// loose, or in two sizes: an order holds each product on one line.
const caseTwiceMessage = "%s is on two lines with different case sizes, and one %s can hold a product only once. Put one of them on a separate %s%s."

func tooManyUnits(count, size int) bool {
	return int64(count)*int64(size) > repository.MaxReceiptUnits
}

// casesText says what a case line counts: "2 cases of 12 (24 units)".
func casesText(count, size int) string {
	word := "cases"
	if count == 1 {
		word = "case"
	}
	return fmt.Sprintf("%d %s of %d (%d units)", count, word, size, count*size)
}

// unitCents is the cost of one unit of a case to the cent, half away from
// zero: what a receipt leaves on file. It is only for telling whether the cost
// on file is this case's.
func unitCents(cents int64, size int) int64 {
	n := int64(size)
	return (2*cents + n) / (2 * n)
}

// unitOfCase is the cost of one unit of a case, to four decimals when it is
// not whole cents: "$2.0833". It is only ever shown.
func unitOfCase(cur currency.Currency, cents int64, size int) string {
	n := int64(size)
	tenK := (cents*200 + n) / (2 * n)
	s := signedAmount(cur, tenK/100)
	if rest := tenK % 100; rest != 0 {
		s += strings.TrimRight(fmt.Sprintf("%02d", rest), "0")
	}
	return s
}

// lineWord is what a line of an order counts, for a message about receiving
// it: "units" or "cases". Line 0 is the whole order, which may have both.
func (h *PurchasingHandler) lineWord(r *http.Request, order, line int64) string {
	o, err := repository.GetPurchaseOrder(r.Context(), h.Pool, workspaceID(r), order)
	if err != nil {
		return "units" // the page the message goes on reports it
	}
	units, cases := false, false
	for _, l := range o.Lines {
		if line == 0 || l.ID == line {
			units, cases = units || !l.ByCase(), cases || l.ByCase()
		}
	}
	switch {
	case units && cases:
		return "units or cases"
	case cases:
		return "cases"
	}
	return "units"
}
