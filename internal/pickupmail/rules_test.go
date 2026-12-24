package pickupmail

import (
	"strings"
	"testing"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/repository"
)

// Each email says what the store's rules mean for this order, and an order
// released because nobody came never blames the store (#1556).
func TestPickupRuleEmails(t *testing.T) {
	t.Setenv("PICKUP_EXPIRY_DISABLED", "")
	const by = "Thu, Dec 31 at 3:04 PM CST"
	base := repository.PickupMail{Number: 7, StoreName: "Tea House", Recipient: "ana@example.test", OrderStatus: domain.OrderStatusOpen, Stage: "ready"}
	compose := func(event string, change func(*repository.PickupMail)) (string, bool) {
		m := base
		m.Event = event
		change(&m)
		msg, ok := Compose(m, "https://app.test", "")
		return msg.Body, ok
	}
	if body, ok := compose(repository.PickupEventReceived, func(m *repository.PickupMail) { m.AcceptBy, m.PolicyNote = by, "Call us first." }); !ok ||
		!strings.Contains(body, "not accepted it by "+by) || !strings.Contains(body, "Call us first.") {
		t.Errorf("confirmation: %s", body)
	}
	for _, event := range []string{repository.PickupEventReady, repository.PickupEventCollectReminder} {
		if body, ok := compose(event, func(m *repository.PickupMail) { m.CollectBy = by }); !ok || !strings.Contains(body, "collect it by "+by) {
			t.Errorf("%s: %s", event, body)
		}
	}
	if body, _ := compose(repository.PickupEventReady, func(*repository.PickupMail) {}); strings.Contains(body, "collect it by") {
		t.Errorf("a deadline that doesn't exist: %s", body)
	}
	for name, change := range map[string]func(*repository.PickupMail){
		"collected meanwhile": func(m *repository.PickupMail) { m.CollectBy, m.OrderStatus = by, domain.OrderStatusFulfilled },
		"back to preparing":   func(m *repository.PickupMail) { m.CollectBy, m.Stage = by, "preparing" },
		"no deadline":         func(*repository.PickupMail) {},
	} {
		if body, ok := compose(repository.PickupEventCollectReminder, change); ok {
			t.Errorf("%s: a reminder was sent: %s", name, body)
		}
	}
	if body, ok := compose(repository.PickupEventCancelled, func(m *repository.PickupMail) {
		m.OrderStatus, m.Expired, m.Uncollected = domain.OrderStatusCancelled, true, true
	}); !ok || !strings.Contains(body, "was not collected in time") || strings.Contains(body, "did not confirm") {
		t.Errorf("released: %s", body)
	}
	// With automatic cancelling off no email promises it. The store's own
	// words stay, and the reminder has nothing left to say.
	t.Setenv("PICKUP_EXPIRY_DISABLED", "true")
	for _, event := range []string{repository.PickupEventReceived, repository.PickupEventReady} {
		if body, ok := compose(event, func(m *repository.PickupMail) { m.AcceptBy, m.CollectBy, m.PolicyNote = by, by, "Call us first." }); !ok ||
			strings.Contains(body, by) || strings.Contains(body, "is cancelled") || strings.Contains(body, "Call us first.") != (event == repository.PickupEventReceived) {
			t.Errorf("%s, switched off: %s", event, body)
		}
	}
	if body, ok := compose(repository.PickupEventCollectReminder, func(m *repository.PickupMail) { m.CollectBy = by }); ok {
		t.Errorf("a reminder was sent while switched off: %s", body)
	}
}
