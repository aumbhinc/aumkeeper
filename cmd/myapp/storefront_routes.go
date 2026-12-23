package main

import (
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"aumkeeper/api/handlers"
)

const storefrontStylesheet = "/static/css/commerce.css"
const storefrontTokens = "/static/css/tokens.css"

var dnsLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

type storefrontHosts struct {
	app         string
	shopDomain  string
	devLoopback bool
	// custom is set only when CUSTOM_DOMAINS_ENABLED=true (#1056).
	custom *customHosts
}

func newStorefrontHosts(baseURL, shopDomain string, devMode bool) storefrontHosts {
	hosts := storefrontHosts{devLoopback: devMode && baseURL == ""}
	if u, err := url.Parse(baseURL); err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.User == nil {
		hosts.app = requestHostname(u.Host)
	}
	domain := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(shopDomain), "."))
	if domain == "" {
		return hosts
	}
	// Leave room for a dot and a maximum-length storefront slug. The app
	// host must be the domain itself or outside the storefront namespace.
	if hosts.app == "" || len(domain) > 189 || !strings.Contains(domain, ".") ||
		!validDNSName(domain) || (hosts.app != domain && inStorefrontDomain(hosts.app, domain)) {
		log.Println("Invalid STOREFRONT_BASE_DOMAIN or BASE_URL; storefront subdomains are disabled")
		return hosts
	}
	hosts.shopDomain = domain
	return hosts
}

func inStorefrontDomain(host, domain string) bool {
	return host == domain || strings.HasSuffix(host, "."+domain)
}

// reservedSlugs are names no storefront can have (the database refuses them
// too). When shops live directly under the app's domain they stay with the app.
var reservedSlugs = map[string]bool{
	"www": true, "api": true, "admin": true, "app": true, "mail": true, "auth": true,
	"support": true, "shop": true, "dashboard": true, "static": true, "assets": true,
}

// servesApp reports whether a host inside the storefront domain is the app's.
func (hosts storefrontHosts) servesApp(host string) bool {
	if hosts.app != hosts.shopDomain {
		return false
	}
	label, sub := strings.CutSuffix(host, "."+hosts.shopDomain)
	return host == hosts.app || (sub && reservedSlugs[label])
}

func (hosts storefrontHosts) route(app, shops http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The edge preserves Host. Forwarded host headers cannot select a shop.
		host := requestHostname(r.Host)
		if hosts.shopDomain != "" && inStorefrontDomain(host, hosts.shopDomain) {
			if !hosts.servesApp(host) {
				hosts.serveSubdomain(w, r, shops, host)
				return
			}
			// www and the other reserved names send visitors to the app's
			// own host, so there is one copy of the app and one sign-in.
			if host != hosts.app {
				http.Redirect(w, r, "https://"+hosts.app+r.URL.RequestURI(), http.StatusPermanentRedirect)
				return
			}
		}
		if hosts.customHostCandidate(host) {
			hosts.serveCustomHost(w, r, shops, host)
			return
		}
		if r.URL.Path == "/shop" || strings.HasPrefix(r.URL.Path, "/shop/") {
			if host == "" || (host != hosts.app && !(hosts.devLoopback && isLoopbackHost(host))) {
				storefrontNotFound(w, r)
				return
			}
			shops.ServeHTTP(w, r)
			return
		}
		app.ServeHTTP(w, r)
	})
}

func (hosts storefrontHosts) serveSubdomain(w http.ResponseWriter, r *http.Request, shops http.Handler, host string) {
	slug, ok := strings.CutSuffix(host, "."+hosts.shopDomain)
	if !ok {
		storefrontNotFound(w, r)
		return
	}
	serveStorefrontHost(w, r, shops, slug)
}

// serveCustomHost serves a shop owner's own domain (#1056). Only the Host
// header picks the shop; X-Forwarded-Host is never read.
func (hosts storefrontHosts) serveCustomHost(w http.ResponseWriter, r *http.Request, shops http.Handler, host string) {
	slug, ok, err := hosts.custom.resolve(r.Context(), host)
	if err != nil {
		log.Print("custom domain lookup unavailable")
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "Store temporarily unavailable", http.StatusServiceUnavailable)
		return
	}
	if !ok {
		storefrontNotFound(w, r)
		return
	}
	serveStorefrontHost(w, r, shops, slug)
}

// serveStorefrontHost serves one shop on a host of its own (a storefront
// subdomain or the owner's domain): the shop's pages and stylesheets only.
func serveStorefrontHost(w http.ResponseWriter, r *http.Request, shops http.Handler, slug string) {
	if !dnsLabel.MatchString(slug) {
		storefrontNotFound(w, r)
		return
	}
	path := "/shop/" + slug
	switch r.URL.EscapedPath() {
	case "/":
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			storefrontNotFound(w, r)
			return
		}
		// Reuse the catalog route and its rate limit, keeping the original
		// request host and query string.
		r = r.Clone(r.Context())
		r.URL.Path, r.URL.RawPath = path, ""
	// path+"/age" answers the store's age check (#1166); without it a
	// visitor on the store's own host could never get past the check.
	case storefrontStylesheet, storefrontTokens, path, path + "/cart", path + "/cart/checkout", path + "/order", path + "/order/recover", path + "/ask", path + "/age":
	default:
		// Product pages (#1192 WP03), product photos and the merchant's
		// logo and banner are the only variable shop paths; the shop mux
		// checks the rest of each one.
		if p := r.URL.EscapedPath(); !strings.HasPrefix(p, path+"/p/") && !strings.HasPrefix(p, path+"/photo/") && !strings.HasPrefix(p, path+"/branding/") {
			storefrontNotFound(w, r)
			return
		}
	}
	shops.ServeHTTP(w, r)
}

func storefrontNotFound(w http.ResponseWriter, r *http.Request) {
	handlers.StorefrontNotFound(w, r)
}

func requestHostname(authority string) string {
	host := authority
	bracketed := strings.HasPrefix(authority, "[")
	if h, port, err := net.SplitHostPort(authority); err == nil {
		if value, err := strconv.ParseUint(port, 10, 16); err != nil || value == 0 {
			return ""
		}
		host = h
	} else if bracketed && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	if bracketed {
		ip, err := netip.ParseAddr(host)
		if err != nil || !ip.Is6() || ip.Zone() != "" {
			return ""
		}
		return ip.String()
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if len(host) > 253 || !validDNSName(host) {
		return ""
	}
	return host
}

func validDNSName(host string) bool {
	for _, label := range strings.Split(host, ".") {
		if !dnsLabel.MatchString(label) {
			return false
		}
	}
	return true
}

func isLoopbackHost(host string) bool {
	ip, err := netip.ParseAddr(host)
	return host == "localhost" || (err == nil && ip.IsLoopback())
}
