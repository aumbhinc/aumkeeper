package domain

import "testing"

func TestIsHighAuthority(t *testing.T) {
	for _, k := range []string{
		"policy_change", "major_spend", "payroll_release", "employment_decision", "legal_commitment",
		"payroll_release.weekly", "payroll_releases", "major_spend2", "payroll_release_x",
		"supplier.legal_terms", "employee_fire", "return_policy", "payroll",
	} {
		if !IsHighAuthority(k) {
			t.Errorf("%s is not high authority", k)
		}
	}
	for _, k := range []string{"reorder", "reorder.supplies", "restock", "send_reminder"} {
		if IsHighAuthority(k) {
			t.Errorf("%s is high authority", k)
		}
	}
}

func TestIsDelegable(t *testing.T) {
	for _, k := range []string{"reorder", "reorder.supplies", "supplier_payment", "customer_reminder.pickup"} {
		if !IsDelegable(k) {
			t.Errorf("%s is not delegable", k)
		}
	}
	for _, k := range []string{"", "Reorder", "reorders", "reorder_x", "majorspend", "major__spend", "pay_roll",
		"hire_staff", "wage_change", "salary_release", "sign_contract", "lease_sign", "refund",
		"payroll_release", "reorder.payroll", "supplier_payment.legal"} {
		if IsDelegable(k) {
			t.Errorf("%s is delegable", k)
		}
	}
}
