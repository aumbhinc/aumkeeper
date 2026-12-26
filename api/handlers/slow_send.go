package handlers

import (
	"net/http"
	"time"

	"aumkeeper/internal/assistant"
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

// planWait is how long starting an Aum session may wait for its plan.
const planWait = time.Minute

// allowSlowModel gives this response longer than the server's WriteTimeout,
// for requests that wait up to wait for a model (zero means the router's
// own limit). Without it a slow answer is paid for and then cut off, and
// trying again pays for it again (#1582).
func allowSlowModel(w http.ResponseWriter, wait time.Duration) {
	if wait <= 0 {
		wait = assistant.DefaultTimeout
	}
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(wait + 15*time.Second))
}
