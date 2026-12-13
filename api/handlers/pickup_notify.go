package handlers

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"aumkeeper/internal/domain"
	"aumkeeper/internal/mail"
	"aumkeeper/internal/repository"
)

// pickupMailTimeout bounds each email, so a slow mail server can't hold the
// customer's confirmation page for long.
const pickupMailTimeout = 5 * time.Second

// sendPickupMail tells the store about a saved order and sends the customer a
// copy. It reports whether the customer's copy was accepted. Failures are
// only logged: the order is already saved.
//
// Anyone can type any address into checkout, so the customer's copy carries
// nothing else the visitor typed. statusURL, when set, is the order's private
// status link; it goes only to the customer, never to the store or the log.
func sendPickupMail(ctx context.Context, db repository.CommerceDB, mailer mail.Mailer, baseURL string, store repository.Storefront, o domain.Order, g repository.GuestPickup, statusURL string) bool {
	if mailer == nil {
		return false
	}
	ctx = context.WithoutCancel(ctx)
	send := func(kind string, m mail.Message) bool {
		mctx, cancel := context.WithTimeout(ctx, pickupMailTimeout)
		defer cancel()
		if err := mailer.Send(mctx, m); err != nil {
			log.Printf("❌ pickup order %d: %s email failed: %v", o.ID, kind, err)
			return false
		}
		return true
	}

	var lines strings.Builder
	for _, it := range o.Items {
		fmt.Fprintf(&lines, "%d × %s: $%.2f\n", it.Quantity, it.Name, it.LineTotal)
	}
	fmt.Fprintf(&lines, "Sales tax: $%.2f\nTotal due: $%.2f\n", o.Tax, o.Total)

	to := store.ContactEmail
	if to == "" {
		qctx, cancel := context.WithTimeout(ctx, pickupMailTimeout)
		defer cancel()
		if err := db.QueryRow(qctx, `SELECT u.email FROM workspace_members m JOIN users u ON u.id=m.user_id WHERE m.workspace_id=$1 AND m.role='owner' ORDER BY u.id LIMIT 1`, store.WorkspaceID).Scan(&to); err != nil {
			log.Printf("❌ pickup order %d: no address for the store alert: %v", o.ID, err)
		}
	}
	if to != "" {
		send("store", mail.Message{
			To:      to,
			Subject: "New pickup order " + o.Code(),
			ReplyTo: g.Email,
			Body: fmt.Sprintf("New online pickup order %s, payment due when the order is ready.\n\nCustomer: %s\nEmail: %s\nPhone: %s\n\n%s\nSee it: %s/orders?id=%d\n",
				o.Code(), g.Name, g.Email, g.Phone, lines.String(), strings.TrimRight(baseURL, "/"), o.ID),
		})
	}

	contact := ""
	if statusURL != "" {
		contact = "\nCheck your order any time (keep this link private):\n" + statusURL + "\n"
	}
	if store.ContactEmail != "" {
		contact += "\nQuestions? Reply to this email.\n"
	}
	return send("customer", mail.Message{
		To:       g.Email,
		FromName: store.DisplayName + " via AumKeeper",
		ReplyTo:  store.ContactEmail,
		Subject:  "Your pickup order " + o.Code(),
		Body: fmt.Sprintf("%s received your order %s.\n\n%s\nPay when your order is ready. The store will let you know.\n%s",
			store.DisplayName, o.Code(), lines.String(), contact),
	})
}
