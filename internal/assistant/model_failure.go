package assistant

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"
)

// msgNotConfigured is shown when the provider rejects AumKeeper's API key
// (#958). Trying again cannot help, so the person is told the team knows,
// not that this is a brief outage.
const msgNotConfigured = "Aum can't answer right now because of a setup problem on our side. Our team has been told; trying again won't help yet."

// rejectedKeyAlert marks the log line that operational alerting watches
// for (#958, #960). It never carries the key or the request.
const rejectedKeyAlert = "ALERT assistant_key_rejected"

// Bounds on how long the person is asked to wait when the provider is
// rate-limiting or overloaded (#959). The provider's own retry-after is
// used within these bounds; without one, busyDefaultWait applies.
const (
	busyMinWait     = 5 * time.Second
	busyMaxWait     = 60 * time.Second
	busyDefaultWait = 20 * time.Second
)

// statusOverloaded is the provider's "overloaded" status.
const statusOverloaded = 529

// busyMessage tells the person roughly when to try again.
func busyMessage(wait time.Duration) string {
	return fmt.Sprintf("Aum is busy right now. Your words are still here; try again in about %d seconds.", int(wait/time.Second))
}

// providerBusy reports whether the provider is rate-limiting (429) or
// overloaded (529) after the SDK's own retry has run.
func providerBusy(err error) bool {
	s := providerStatus(err)
	return s == http.StatusTooManyRequests || s == statusOverloaded
}

// busyWait is how long to ask the person to wait: the provider's
// retry-after-ms or retry-after (seconds or an HTTP date), bounded to
// [busyMinWait, busyMaxWait], or busyDefaultWait when it sent none.
func busyWait(err error, now time.Time) time.Duration {
	var apiErr *anthropic.Error
	if !errors.As(err, &apiErr) || apiErr.Response == nil {
		return busyDefaultWait
	}
	return retryAfter(apiErr.Response.Header, now)
}

func retryAfter(h http.Header, now time.Time) time.Duration {
	wait := time.Duration(-1)
	if v := strings.TrimSpace(h.Get("retry-after-ms")); v != "" {
		if ms, err := strconv.ParseFloat(v, 64); err == nil && ms >= 0 {
			wait = time.Duration(ms * float64(time.Millisecond))
		}
	}
	if v := strings.TrimSpace(h.Get("retry-after")); wait < 0 && v != "" {
		if sec, err := strconv.ParseFloat(v, 64); err == nil && sec >= 0 {
			wait = time.Duration(sec * float64(time.Second))
		} else if at, err := http.ParseTime(v); err == nil {
			wait = max(at.Sub(now), 0)
		}
	}
	switch {
	case wait < 0:
		return busyDefaultWait
	case wait < busyMinWait:
		return busyMinWait
	case wait > busyMaxWait:
		return busyMaxWait
	}
	// Whole seconds, rounded up, so the message and the wait agree.
	return (wait + time.Second - 1).Truncate(time.Second)
}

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
	if providerBusy(err) {
		wait := busyWait(err, time.Now())
		log.Printf("⚠️ %s: provider busy (HTTP %d), asked to wait %s%s", where, providerStatus(err), wait, detail)
		return Result{Kind: KindError, Message: busyMessage(wait), Retry: true, RetryAfter: int(wait / time.Second)}
	}
	log.Printf("⚠️ %s: model call failed%s: %v", where, detail, err)
	return Result{Kind: KindError, Message: msgUnavailable, Retry: true}
}
