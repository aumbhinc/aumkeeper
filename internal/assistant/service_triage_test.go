package assistant

import "testing"

func TestRouteServiceRequest(t *testing.T) {
	for _, tc := range []struct {
		category, queue string
		review          bool
	}{
		{"product_question", "customer_service", false},
		{"order_status", "customer_service", false},
		{"refund", "customer_service", true},
		{"complaint", "customer_service", true},
		{"privacy_request", "customer_service", true},
		{"sales_inquiry", "sales", false},
		{"discount", "sales", true},
		{"credit_request", "sales", true},
		{"shift_question", "workforce", true},
		{"schedule_change", "workforce", true},
		{"payroll", "workforce", true},
		{"employment_decision", "workforce", true},
	} {
		got, err := RouteServiceRequest(tc.category)
		if err != nil || got.Queue != tc.queue || got.RequiresHumanReview != tc.review {
			t.Fatalf("%s: got %+v, %v", tc.category, got, err)
		}
	}
	for _, category := range []string{"", "unknown", "execute"} {
		if _, err := RouteServiceRequest(category); err == nil {
			t.Fatal("expected unknown category rejection")
		}
	}
}
