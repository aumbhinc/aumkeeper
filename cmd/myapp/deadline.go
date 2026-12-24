package main

import (
	"context"
	"net/http"
	"time"
)

const (
	// writeTimeout is the server's limit on answering a request. Past it
	// the connection is closed and the customer sees no page at all.
	writeTimeout = 10 * time.Second
	// stripeBudget bounds all of one request's Stripe calls, leaving time
	// to answer. The Stripe client's own timeout applies to each call, and
	// checkout makes up to four.
	stripeBudget = 8 * time.Second
	// On shutdown, requests get requestDrain to finish and then the email
	// being sent gets emailDrain. fly.toml's kill_timeout outlasts both.
	requestDrain = 10 * time.Second
	emailDrain   = 15 * time.Second
)

// withDeadline cancels the request's context after d, so a hung dependency
// fails while there is still time to tell the customer.
func withDeadline(d time.Duration, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), d)
		defer cancel()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}
