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
