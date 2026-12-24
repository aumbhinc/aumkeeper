package handlers

import (
	"bytes"
	"encoding/json"
	"hash/maphash"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"aumkeeper/internal/render"
)

// FounderDirect discloses a contact option only in a successful POST response.
// No access cookie, database record, or reusable capability is issued.
type FounderDirect struct {
	renderer                      *render.Renderer
	host, siteKey, secret, number string
	client                        *http.Client
	perIP, total                  *RateLimiter
	ipSeed                        maphash.Seed
}

var directNumber = regexp.MustCompile(`^\+[1-9][0-9]{7,14}$`)

func NewFounderDirect(renderer *render.Renderer, baseURL string, store RateLimitStore) *FounderDirect {
	if os.Getenv("FOUNDER_DIRECT_ENABLED") != "true" || os.Getenv("FOUNDER_DIRECT_AVAILABLE") != "true" {
		return nil
	}
	u, err := url.Parse(baseURL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return nil
	}
	key, secret, number := os.Getenv("TURNSTILE_SITE_KEY"), os.Getenv("TURNSTILE_SECRET_KEY"), os.Getenv("FOUNDER_DIRECT_NUMBER")
	// Never enable with Cloudflare's always-pass developer keys.
	for _, v := range []string{key, secret} {
		if strings.TrimSpace(v) == "" || strings.Contains(v, "x0000000000000000") {
			return nil
		}
	}
	if !directNumber.MatchString(number) || key == secret || strings.Contains(key, number[1:]) {
		return nil
	}
	return &FounderDirect{
		renderer: renderer, host: u.Hostname(),
		siteKey: key, secret: secret, number: number,
		client: &http.Client{
			Timeout:       5 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		ipSeed: maphash.MakeSeed(),
		perIP:  NewRateLimiter(5, time.Minute),
		total:  NewRateLimiter(60, time.Minute).WithStore(store, "founder-direct"),
	}
}

func (h *FounderDirect) verify(r *http.Request, token string) bool {
	form := url.Values{"secret": {h.secret}, "response": {token}}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, "https://challenges.cloudflare.com/turnstile/v0/siteverify", strings.NewReader(form.Encode()))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := h.client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16385))
	var result struct {
		Success          bool
		Hostname, Action string
	}
	return err == nil && len(body) <= 16384 && json.Unmarshal(body, &result) == nil && result.Success && strings.EqualFold(result.Hostname, h.host) && result.Action == "founder_direct"
}

func (h *FounderDirect) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Referrer-Policy", "strict-origin")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	policy := "default-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'; style-src 'self' 'unsafe-inline'; img-src 'self'; manifest-src 'self'"
	w.Header().Set("Content-Security-Policy", policy)
	if h == nil || !strings.EqualFold(r.Host, h.host) {
		http.NotFound(w, r)
		return
	}
	var view struct{ SiteKey, Number, Error string }
	status := http.StatusOK
	if r.Method == http.MethodPost {
		// Only the aggregate count is shared. Keep raw addresses out of the
		// in-memory limiter too, since inactive keys can outlive the window.
		bucket := strconv.FormatUint(maphash.String(h.ipSeed, clientIP(r)), 16)
		if !h.perIP.Allow(bucket) || !h.total.Allow("all") {
			w.Header().Set("Retry-After", "60")
			status, view.Error = http.StatusTooManyRequests, "Too many attempts. Please wait a minute before trying again."
		} else {
			r.Body = http.MaxBytesReader(w, r.Body, 8192)
			err := r.ParseForm()
			tokens := r.PostForm["cf-turnstile-response"]
			if err != nil || len(tokens) != 1 || len(tokens[0]) == 0 || len(tokens[0]) > 2048 || !h.verify(r, tokens[0]) {
				status, view.Error = http.StatusForbidden, "We could not verify this request. Try the check again or contact support."
			} else {
				view.Number = h.number
			}
		}
	} else if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if view.Number == "" && status != http.StatusTooManyRequests {
		view.SiteKey = h.siteKey
		w.Header().Set("Content-Security-Policy", policy+"; script-src https://challenges.cloudflare.com; frame-src https://challenges.cloudflare.com")
	}
	// Exclude the shared page scripts, including on the verified response.
	var buf bytes.Buffer
	if err := h.renderer.Tmpl.ExecuteTemplate(&buf, "founder-direct", view); err != nil {
		http.Error(w, "Contact unavailable", 500)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}
