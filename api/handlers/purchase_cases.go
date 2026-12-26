package handlers

import (
	"log"
	"maps"
	"net/http"
	"slices"
	"strings"

	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// Buying by the case is released in two steps (#1743), and this is the first:
// the records understand cases and no form offers them.

// caseFields are the parts of a field's name that say it is a case size.
var caseFields = []string{"caseunits", "case_units", "percase", "per_case"}

// hasCaseSize reports whether a form says how many units are in a case. While
// the second step is being deployed, its forms and script can be sent to a
// machine that still runs this release, which would take 2 cases for 2 units
// at a case's cost. Such a form is refused whole.
//
// Every form of the second step, and the Ask Aum script, must therefore send
// the case size of every case line under a name this matches: one that holds
// "caseunits", "case_units", "percase" or "per_case", whatever its capitals.
// The second step replaces the guard with reading the field.
func hasCaseSize(r *http.Request) bool {
	for name, vals := range r.Form { // the body and the address
		if name = strings.ToLower(name); !slices.ContainsFunc(caseFields, func(f string) bool { return strings.Contains(name, f) }) {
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

// refuseCases answers a form with a case size that this machine did not
// record. The other machine may be recording the same form at this moment, so
// the page speaks only for itself, and it offers the same form under the same
// one-time key, which both releases recognize once it has recorded.
//
// It is a 409 and not a 503: a 5xx would alert the team for every form.
func refuseCases(rd *render.Renderer, w http.ResponseWriter, r *http.Request) {
	log.Printf("⏳ purchasing: a form with a case size was refused during a deploy: %s", r.URL.Path)
	v := render.PurchaseWaitView{Path: r.URL.Path}
	for _, name := range slices.Sorted(maps.Keys(r.Form)) {
		if name == render.BusinessField {
			continue // every form gets its own
		}
		for _, value := range r.Form[name] {
			v.Fields = append(v.Fields, render.FormField{Name: name, Value: value})
		}
	}
	w.Header().Set("Cache-Control", "private, no-store")
	rd.RenderStatus(w, http.StatusConflict, "purchase_wait", &render.RenderData{
		Account: accountFor(r), Title: "Send this again", Description: "AumKeeper is being updated", Page: "products", PurchaseWait: v,
	})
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
