package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"aumkeeper/internal/domain"
)

func staffPayPost(values url.Values) *http.Request {
	r := httptest.NewRequest(http.MethodPost, "/staffs/1/edit", strings.NewReader(values.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return r
}

// A member's save must keep the stored pay, whatever the form posts.
func TestStaffFromFormMemberKeepsStoredPay(t *testing.T) {
	current := domain.Staff{Wage: 21.5, DependentClaims: 2, PaymentFrequency: "biweekly"}
	values := url.Values{
		"firstName":        {"Ana"},
		"lastName":         {"Lee"},
		"wage":             {"0.01"},
		"dependentClaims":  {"9"},
		"paymentFrequency": {"weekly"},
	}
	staff, _, errs := staffFromForm(staffPayPost(values), false, current)
	if staff.Wage != 21.5 || staff.DependentClaims != 2 || staff.PaymentFrequency != "biweekly" {
		t.Fatalf("pay changed for a member: wage=%v dependents=%d frequency=%q",
			staff.Wage, staff.DependentClaims, staff.PaymentFrequency)
	}
	for _, k := range []string{"wage", "dependentClaims", "paymentFrequency"} {
		if errs[k] != "" {
			t.Errorf("member save reported %s error: %q", k, errs[k])
		}
	}
}

// A member's form has no pay fields at all, so a blank pay value must not
// block the save.
func TestStaffFromFormMemberIgnoresUnparsablePay(t *testing.T) {
	current := domain.Staff{Wage: 18}
	values := url.Values{"firstName": {"Ana"}, "wage": {"abc"}}
	staff, _, errs := staffFromForm(staffPayPost(values), false, current)
	if staff.Wage != 18 {
		t.Fatalf("wage = %v, want 18", staff.Wage)
	}
	if errs["wage"] != "" {
		t.Errorf("wage error for a member: %q", errs["wage"])
	}
}

// An owner or admin's pay is read from the form and checked.
func TestStaffFromFormManagerParsesPay(t *testing.T) {
	values := url.Values{
		"firstName":        {"Ana"},
		"wage":             {"18.50"},
		"dependentClaims":  {"1"},
		"paymentFrequency": {"weekly"},
	}
	staff, _, _ := staffFromForm(staffPayPost(values), true, domain.Staff{Wage: 1})
	if staff.Wage != 18.5 || staff.DependentClaims != 1 || staff.PaymentFrequency != "weekly" {
		t.Fatalf("manager pay not read: wage=%v dependents=%d frequency=%q",
			staff.Wage, staff.DependentClaims, staff.PaymentFrequency)
	}

	bad := url.Values{"firstName": {"Ana"}, "wage": {"abc"}}
	_, _, errs := staffFromForm(staffPayPost(bad), true, domain.Staff{})
	if errs["wage"] == "" {
		t.Error("manager typo in wage was not reported")
	}
}

// Payroll is refused for anyone who is not an owner or admin.
func TestPayrollRefusesMembers(t *testing.T) {
	h := NewPayrollHandler(nil, nil) // nil service: must never be reached
	for _, acct := range []domain.Account{
		{Role: domain.RoleMember, Workspace: &domain.Workspace{}},
		{},
	} {
		r := httptest.NewRequest(http.MethodGet, "/payroll", nil)
		r = r.WithContext(context.WithValue(r.Context(), accountKey{}, acct))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if rec.Code != http.StatusForbidden {
			t.Errorf("role %q: status = %d, want 403", acct.Role, rec.Code)
		}
	}
}

// Pay must stay hidden when a request has no account. canManage fails open
// for that case; payAllowed must not.
func TestPayAllowedFailsClosed(t *testing.T) {
	bare := httptest.NewRequest(http.MethodGet, "/schedule", nil)
	if payAllowed(bare) {
		t.Error("request with no account can see pay")
	}
	owner := httptest.NewRequest(http.MethodGet, "/schedule", nil)
	owner = owner.WithContext(context.WithValue(owner.Context(), accountKey{},
		domain.Account{Role: domain.RoleOwner, Workspace: &domain.Workspace{}}))
	if !payAllowed(owner) {
		t.Error("owner cannot see pay")
	}
}

// A pay frequency stored with no wage was a default, not a choice, so the
// edit form leaves it blank (#1396).
func TestEditFormLeavesUnchosenFrequencyBlank(t *testing.T) {
	if f := formDataFrom(domain.Staff{PaymentFrequency: "monthly"}); f.PaymentFrequency != "" {
		t.Errorf("no wage: frequency %q is preselected", f.PaymentFrequency)
	}
	if f := formDataFrom(domain.Staff{Wage: 3000, PaymentFrequency: "monthly"}); f.PaymentFrequency != "monthly" {
		t.Errorf("a chosen frequency was lost: %q", f.PaymentFrequency)
	}
}
