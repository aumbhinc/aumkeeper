package assistant

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"

	"aumkeeper/internal/aispend"
	"aumkeeper/internal/alerts"
)

// Provider health (#960): the operator is emailed, through the existing
// alert path, when the provider rejects AumKeeper's credentials or when
// provider errors pile up. Alerts carry only the HTTP status and counts:
// never the key, the request or anything a customer typed.

const (
	// DefaultProviderErrorThreshold provider errors within
	// DefaultProviderErrorWindow raise one alert.
	DefaultProviderErrorThreshold = 5
	DefaultProviderErrorWindow    = 10 * time.Minute

	providerAuthKey   = "ask-aum-provider-auth"
	providerErrorsKey = "ask-aum-provider-errors"
)

// ProviderHealth classifies failed provider calls and alerts. Safe for
// concurrent use; a nil *ProviderHealth does nothing.
type ProviderHealth struct {
	reporter alerts.Notifier
	errors   alerts.Window
	auth     alerts.Window
}

// NewProviderHealth alerts through r when threshold provider errors happen
// within window, and once per window when the provider rejects the key.
// A nil r (alerts off) makes it a no-op. now may be nil.
func NewProviderHealth(r alerts.Notifier, threshold int, window time.Duration, now func() time.Time) *ProviderHealth {
	if r == nil {
		return nil
	}
	return &ProviderHealth{
		reporter: r,
		errors:   alerts.Window{Threshold: threshold, Every: window, Now: now},
		auth:     alerts.Window{Threshold: 1, Every: window, Now: now},
	}
}

// Record looks at the outcome of one provider call. It never changes err.
func (h *ProviderHealth) Record(err error) {
	if h == nil || err == nil || errors.Is(err, context.Canceled) {
		return // a caller that gave up says nothing about the provider
	}
	if _, ok := aispend.IsLimit(err); ok {
		return // our own spending cap refused the call before it was sent (#905)
	}
	var apiErr *anthropic.Error
	if errors.As(err, &apiErr) {
		switch s := apiErr.StatusCode; {
		case s == http.StatusUnauthorized || s == http.StatusForbidden:
			if h.auth.Note() {
				h.reporter.Report(providerAuthKey,
					"Ask Aum: the AI provider rejected our credentials",
					"The provider answered HTTP "+itoa(s)+" to an Ask Aum call, so Ask Aum is down for everyone until the API key is fixed. Check the key and its permissions; retrying will not help.")
			}
			return
		case s == http.StatusTooManyRequests || s >= 500:
		default:
			return // other 4xx are about one request, not provider health
		}
	}
	if h.errors.Note() {
		h.reporter.Report(providerErrorsKey,
			"Ask Aum: AI provider errors are piling up",
			"At least "+itoa(h.errors.Threshold)+" Ask Aum calls to the AI provider failed within "+h.errors.Every.String()+" (rate limits, outages or timeouts). Check the provider's status page and the app logs.")
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for ; n > 0; n /= 10 {
		i--
		b[i] = byte('0' + n%10)
	}
	return string(b[i:])
}

var providerHealth atomic.Pointer[ProviderHealth]

// SetProviderHealth installs the process-wide recorder (nil turns it off).
func SetProviderHealth(h *ProviderHealth) { providerHealth.Store(h) }

// noteProviderError records err and returns it unchanged, so call sites
// can write `return nil, noteProviderError(err)`.
func noteProviderError(err error) error {
	providerHealth.Load().Record(err)
	return err
}
