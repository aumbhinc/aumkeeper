package assistant

import "errors"

// ServiceRoute is an advisory routing decision, never permission to act.
type ServiceRoute struct {
	Queue               string
	RequiresHumanReview bool
}

// RouteServiceRequest maps a validated request category to a work queue.
// Categories are not trusted authorization claims; downstream services
// must independently verify identity, permissions and proposed actions.
func RouteServiceRequest(category string) (ServiceRoute, error) {
	switch category {
	case "product_question", "order_status":
		return ServiceRoute{"customer_service", false}, nil
	case "refund", "complaint", "privacy_request":
		return ServiceRoute{"customer_service", true}, nil
	case "sales_inquiry":
		return ServiceRoute{"sales", false}, nil
	case "discount", "credit_request":
		return ServiceRoute{"sales", true}, nil
	case "shift_question", "schedule_change", "payroll", "employment_decision":
		return ServiceRoute{"workforce", true}, nil
	default:
		return ServiceRoute{}, errors.New("assistant: unsupported service category")
	}
}
