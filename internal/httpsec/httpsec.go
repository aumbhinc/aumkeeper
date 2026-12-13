// Package httpsec holds site-wide HTTP protections: security headers,
// cross-site request blocking and per-visitor rate limits. It uses only the
// standard library so it can wrap any handler.
package httpsec

import (
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// googleTagHosts serve the Google Ads tag (internal/adtag), which public
// pages load only when GOOGLE_ADS_TAG_ID is set.
const googleTagHosts = "https://www.googletagmanager.com https://www.googleadservices.com https://googleads.g.doubleclick.net"

// ContentSecurityPolicy is the default policy for every page. Pages still
// use inline scripts and on* attributes, so script-src allows
// 'unsafe-inline' for now; the other directives block framing, plugins,
// <base> hijacking and forms posting to other sites.
const ContentSecurityPolicy = "default-src 'self'; " +
	"script-src 'self' 'unsafe-inline' https://cdn.jsdelivr.net " + googleTagHosts + "; " +
	"style-src 'self' 'unsafe-inline' https://fonts.googleapis.com; " +
	"font-src 'self' data: https://fonts.gstatic.com; " +
	"img-src 'self' data: blob: https:; " +
	"media-src 'self' blob: https:; " +
	"connect-src 'self' " + googleTagHosts + " https://www.google.com https://*.google-analytics.com; " +
	"frame-src https://td.doubleclick.net https://www.googletagmanager.com; " +
	"frame-ancestors 'none'; " +
	"base-uri 'self'; " +
	"object-src 'none'; " +
	// Stripe Checkout and the customer portal are reached by redirect
	// after a form post, which form-action also governs.
	"form-action 'self' https://checkout.stripe.com https://billing.stripe.com"

// HeaderOptions configures Headers.
type HeaderOptions struct {
	// HSTS sends Strict-Transport-Security on HTTPS requests. Leave it off
	// in local development.
	HSTS bool
}

// Headers sets default security headers before calling next. A handler can
// still override any of them (for example a stricter CSP on uploaded files).
func Headers(next http.Handler, opts HeaderOptions) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", ContentSecurityPolicy)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "strict-origin-when-cross-origin")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Permissions-Policy", "geolocation=(), payment=(), usb=()")
		if opts.HSTS && IsHTTPS(r) {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		next.ServeHTTP(w, r)
	})
}

// IsHTTPS reports whether the visitor connected over HTTPS, directly or
// through Fly's proxy (which terminates TLS and sets X-Forwarded-Proto).
func IsHTTPS(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

// SameOrigin rejects state-changing requests (anything but GET, HEAD and
// OPTIONS) that a browser sent from another site. This stops cross-site
// request forgery without tokens in every form.
//
// It trusts Sec-Fetch-Site when present (all current browsers send it),
// then falls back to comparing Origin with the request host. Requests with
// neither header did not come from a browser page, so they carry no
// visitor's cookies and are let through. exempt may name endpoints called
// by other servers, such as payment webhooks.
func SameOrigin(next http.Handler, exempt func(*http.Request) bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if safeMethod(r.Method) || (exempt != nil && exempt(r)) || sameOrigin(r) {
			next.ServeHTTP(w, r)
			return
		}
		http.Error(w, "This request came from another site and was blocked.", http.StatusForbidden)
	})
}

func safeMethod(m string) bool {
	return m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions
}

// IsSameOrigin reports whether SameOrigin would let r through: a handler
// that checks again must use this, not Sec-Fetch-Site alone, or browsers
// that do not send that header are blocked from the page (#144).
func IsSameOrigin(r *http.Request) bool { return sameOrigin(r) }

func sameOrigin(r *http.Request) bool {
	switch r.Header.Get("Sec-Fetch-Site") {
	case "same-origin", "none":
		return true
	case "":
		// Older browser or not a browser: check Origin below.
	default: // same-site, cross-site
		return false
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false // includes Origin: null
	}
	return strings.EqualFold(u.Host, r.Host)
}

// Limiter is satisfied by handlers.RateLimiter.
type Limiter interface {
	Allow(key string) bool
}

// RateLimit answers 429 Too Many Requests once a visitor (by IP) passes
// the limiter's allowance. retryAfter is sent as a hint to clients.
func RateLimit(l Limiter, retryAfter time.Duration, next http.Handler) http.Handler {
	secs := strconv.Itoa(int(retryAfter.Round(time.Second) / time.Second))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if l != nil && !l.Allow(ClientIP(r)) {
			w.Header().Set("Retry-After", secs)
			http.Error(w, "Too many requests. Please wait a moment and try again.", http.StatusTooManyRequests)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// ClientIP returns the visitor's IP. On Fly the proxy sets Fly-Client-IP;
// elsewhere the TCP peer address is used. X-Forwarded-For is not trusted
// because clients can set it.
func ClientIP(r *http.Request) string {
	if ip := strings.TrimSpace(r.Header.Get("Fly-Client-IP")); ip != "" {
		return ip
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		return host
	}
	return r.RemoteAddr
}
