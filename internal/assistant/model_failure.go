package assistant

import (
	"errors"
	"log"
	"net/http"

	"github.com/anthropics/anthropic-sdk-go/v2"
)

// msgNotConfigured is shown when the provider rejects AumKeeper's API key
// (#958). Trying again cannot help, so the person is told the team knows,
// not that this is a brief outage.
const msgNotConfigured = "Aum can't answer right now because of a setup problem on our side. Our team has been told; trying again won't help yet."

// rejectedKeyAlert marks the log line that operational alerting watches
// for (#958, #960). It never carries the key or the request.
const rejectedKeyAlert = "ALERT assistant_key_rejected"

// providerStatus returns the HTTP status of a provider API error, or 0
// when err is not one (a network failure, a decode error, our own error).
func providerStatus(err error) int {
	var apiErr *anthropic.Error
	if errors.As(err, &apiErr) {
		return apiErr.StatusCode
	}
	return 0
}

// keyRejected reports whether the provider refused the API key itself:
// 401 (invalid key) or 403 (key without permission).
func keyRejected(err error) bool {
	s := providerStatus(err)
	return s == http.StatusUnauthorized || s == http.StatusForbidden
}

// modelFailure turns a failed model call that was neither a refusal nor a
// timeout into the Result the person sees, and logs it once. where names
// the caller in the log ("assistant", "public assistant"); detail is
// extra context such as the workspace. Neither the person's words nor
// the key are ever logged.
func modelFailure(where, detail string, err error) Result {
	if keyRejected(err) {
		log.Printf("%s: %s: provider rejected the API key (HTTP %d)%s", rejectedKeyAlert, where, providerStatus(err), detail)
		return Result{Kind: KindError, Message: msgNotConfigured, Retry: false}
	}
	log.Printf("⚠️ %s: model call failed%s: %v", where, detail, err)
	return Result{Kind: KindError, Message: msgUnavailable, Retry: true}
}
