package handlers

import (
	"net/http"
	"time"

	"aumkeeper/internal/mail"
)

// allowSlowSend gives this response longer than the server's WriteTimeout,
// for requests that email a PDF and so may use the whole send timeout.
// Without it a slow mail server leaves the customer with no page at all,
// not knowing whether the email went.
func allowSlowSend(w http.ResponseWriter) {
	// Writers that don't support deadlines (tests) keep the default.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(mail.DefaultSendTimeout + 15*time.Second))
}
