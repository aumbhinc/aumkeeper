package handlers

import (
	"net/http"
	"strings"

	"aumkeeper/internal/repository"
)

// Buying by the case is released in two steps (#1743), and this is the first:
// the records understand cases and no form offers them.

// caseFormMessage answers a form this release can't take.
const caseFormMessage = "AumKeeper is being updated. Wait a minute, then send this again. Nothing was recorded."

// hasCaseSize reports whether a form says how many units are in a case. While
// the second step is being deployed, its forms and script can be sent to a
// machine that still runs this release, which would take 2 cases for 2 units
// at a case's cost. Such a form is refused whole. The second step replaces
// this with reading the field.
func hasCaseSize(r *http.Request) bool {
	for name, vals := range r.PostForm {
		if !strings.HasPrefix(name, "caseUnits") { // also caseUnits[0], caseUnits-0
			continue
		}
		for _, v := range vals {
			if v = strings.TrimSpace(v); v != "" && v != "1" {
				return true
			}
		}
	}
	return false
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
