package handlers

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/render"
	"aumkeeper/internal/services"
)

const notDollars = "Amounts here are in Rs, not $."

// Every form's text passes through typedMoney, so in a US business each
// reader still gets exactly what was typed. usAmounts says what it makes of it.
func TestTypedMoneyLeavesUSTextAlone(t *testing.T) {
	requests := map[string]*http.Request{
		"USD":        postIn("USD", "/", nil),
		"no setting": postIn("", "/", nil),
		"no account": httptest.NewRequest(http.MethodPost, "/", nil),
	}
	for name, r := range requests {
		for _, tc := range usAmounts {
			for _, in := range []string{tc.in, " " + tc.in + " "} {
				if got, err := typedMoney(r, in); err != nil || got != in {
					t.Errorf("%s: %q became %q, %v", name, in, got, err)
				}
			}
		}
	}
}

func TestLedgerInRupees(t *testing.T) {
	rnd := featureRenderer(t)
	for in, want := range map[string]string{
		"Rs 1,23,456.50": "123456.5", "123,456.50": "123456.5", "रु १२": "12", "50": "50",
		"-50": "no", "1,2,3": "no", "$50": "no", "50 USD": "no", "": "no",
	} {
		if got := ledgerSaves(t, rnd, "NPR", in); got != want {
			t.Errorf("ledger saves %q as %s, want %s", in, got, want)
		}
	}
	_, rec := postLedger(rnd, "NPR", "$50")
	if body := rec.Body.String(); !strings.Contains(body, notDollars) || !strings.Contains(body, `value="$50"`) {
		t.Error("the form should say why $50 was refused and keep what was typed")
	}
}

func TestProductFormInRupees(t *testing.T) {
	r := postIn("NPR", "/addproduct", nil)
	p, errs := productFromTypedForm(r, render.ProductFormData{Price: "Rs 1,23,456.50", Cost: "रु 100", WholesalePrice: "1,20,000"})
	if len(errs) != 0 || p.Price != 123456.5 || p.Cost != 100 || p.WholesalePrice == nil || *p.WholesalePrice != 120000 {
		t.Errorf("%+v %v", p, errs)
	}
	_, errs = productFromTypedForm(r, render.ProductFormData{Price: "$50", Cost: "20", WholesalePrice: "$40"})
	if !strings.HasPrefix(errs["price"], notDollars) || !strings.HasPrefix(errs["wholesalePrice"], notDollars) || errs["cost"] != "" {
		t.Errorf("dollars in a rupee business: %v", errs)
	}
}

func TestWageInRupees(t *testing.T) {
	staff, _, _ := staffFromForm(postIn("NPR", "/staff", url.Values{"wage": {"Rs 1,250"}}), true, domain.Staff{})
	if staff.Wage != 1250 {
		t.Errorf("wage = %v", staff.Wage)
	}
	staff, form, errs := staffFromForm(postIn("NPR", "/staff", url.Values{"wage": {"$20"}}), true, domain.Staff{})
	if staff.Wage != 0 || form.Wage != "$20" || !strings.HasPrefix(errs["wage"], notDollars) {
		t.Errorf("wage = %v, typed %q, %v", staff.Wage, form.Wage, errs)
	}
}

func TestCashDrawerInRupees(t *testing.T) {
	drawer := func(form url.Values) (domain.DrawerAction, error) {
		r := postIn("NPR", "/cash-drawer", form)
		if err := r.ParseForm(); err != nil {
			t.Fatal(err)
		}
		return drawerAction(r)
	}
	if a, err := drawer(url.Values{"action": {"open"}, "amount": {"Rs 1,500"}}); err != nil || a.Cents != 150000 {
		t.Errorf("open = %+v, %v", a, err)
	}
	if a, err := drawer(url.Values{"action": {"open"}, "amount": {"$50"}}); err == nil || !strings.HasPrefix(err.Error(), notDollars) {
		t.Errorf("open with dollars = %+v, %v", a, err)
	}
	if a, err := drawer(url.Values{"action": {"close"}, "counted-cash": {"$50"}}); err == nil || len(a.Counted) != 0 {
		t.Errorf("count in dollars = %+v, %v", a, err)
	}
}

// The targets handler refuses dollars before its service is reached.
func TestTargetsInRupees(t *testing.T) {
	spy := &targetRepoSpy{}
	h := NewTargetsHandler(nil, services.NewTargetService(spy, nil, nil))
	owner := domain.Account{User: domain.User{ID: 1}, Role: domain.RoleOwner, Workspace: &domain.Workspace{ID: 1, Currency: "NPR"}}
	form := url.Values{"measure": {"sales"}, "target": {"$500"}, "from": {"2026-12-01"}, "to": {"2026-12-31"}, "reason": {"why"}}
	for _, p := range []string{"/targets", "/targets/{id}/revise"} {
		if rec := targetPost(h, "POST "+p, "/targets", owner, form); rec.Header().Get("Location") != "/targets?err=money" {
			t.Errorf("%s: %d to %q", p, rec.Code, rec.Header().Get("Location"))
		}
	}
	if len(spy.calls) != 0 {
		t.Errorf("dollars were saved: %v", spy.calls)
	}
	form.Set("target", "Rs 1,23,456")
	targetPost(h, "POST /targets", "/targets", owner, form)
	if len(spy.calls) != 1 {
		t.Errorf("a target in rupees was not saved: %v", spy.calls)
	}
}
