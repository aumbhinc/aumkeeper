package handlers

import (
	"context"

	"aumkeeper/internal/mail"
	"aumkeeper/internal/pickupmail"
	"aumkeeper/internal/repository"
)

// pickupMailTimeout bounds each email, so a slow mail server can't hold the
// customer's confirmation page for long.
const pickupMailTimeout = pickupmail.SendTimeout

// sendCheckoutMail sends the store alert and the customer's confirmation
// that checkout queued with the order (#529), and reports whether the
// customer's copy was accepted. Anything not sent now stays queued and the
// background sender retries it, so checkout always succeeds. statusURL is
// the private order link; it goes only into the customer's copy.
func sendCheckoutMail(ctx context.Context, db repository.CommerceDB, mailer mail.Mailer, baseURL string, workspaceID, orderID int, statusURL string) bool {
	if mailer == nil {
		return false
	}
	pickupmail.DeliverNow(ctx, db, mailer, baseURL, workspaceID, orderID, repository.PickupEventStoreReceived, "")
	out, ok := pickupmail.DeliverNow(ctx, db, mailer, baseURL, workspaceID, orderID, repository.PickupEventReceived, statusURL)
	return ok && out.Status == repository.PickupMailAccepted
}
