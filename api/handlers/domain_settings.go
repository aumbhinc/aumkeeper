package handlers

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"aumkeeper/internal/customdomain"
	"aumkeeper/internal/domain"
	"aumkeeper/internal/httpsec"
	"aumkeeper/internal/render"
	"aumkeeper/internal/repository"
)

// DomainSettingsPath is the owner's "Your domain" page (#1057).
const DomainSettingsPath = "/online-store/domain"

// DomainSettings configures the "Your domain" page, where a shop owner
// connects a domain they own (GoDaddy, Namecheap and so on) to their
// AumKeeper storefront (#1057, epic #1061).
type DomainSettings struct {
	// Enabled is CUSTOM_DOMAINS_ENABLED == "true". Off, or with a nil
	// Store, the page only explains URL forwarding to the shop link.
	Enabled bool
	Store   customdomain.Store
	// Ents decides the plan: Free gets no custom domain, Intelligent one,
	// Specialist one with managed setup help. Nil refuses (fail closed).
	Ents Entitlements
	// ShopLink returns the workspace's public shop address, or "" when it
	// has no storefront yet.
	ShopLink func(ctx context.Context, workspaceID int) (string, error)
	// Reserved are AumKeeper's own domains (the app host and
	// STOREFRONT_BASE_DOMAIN); nobody can connect them or their subdomains.
	Reserved []string
	// DNS targets from CUSTOM_DOMAIN_CNAME_TARGET, CUSTOM_DOMAIN_IPV4 and
	// CUSTOM_DOMAIN_IPV6.
	CNAMETarget, IPv4, IPv6 string
	// SupportEmail is shown to Specialist owners for setup help.
	SupportEmail string
}

// maxCustomDomains is how many live domains one storefront may have. The
// apex and its www count as one (the owner adds one of them; forwarding
// covers the other).
const maxCustomDomains = 1

// domainRecord is one DNS record the owner adds at their provider.
type domainRecord struct {
	Type, Name, Value string
}

type domainRow struct {
	ID          int64
	Hostname    string
	Status      string // Pending, Connected, Needs attention, Removed
	StatusClass string
	Detail      string
	Records     []domainRecord
	Removable   bool
}

type domainSettingsView struct {
	Account      render.AccountBar
	Enabled      bool
	ShopLink     string
	Allowed      bool // the plan includes a custom domain
	Managed      bool // Specialist: we set it up with them
	PlanUnknown  bool // the plan could not be read
	CanAdd       bool
	Domains      []domainRow
	Error        string
	Notice       string
	Value        string
	SupportEmail string
}

var domainNotices = map[string]string{
	"added":   "Domain added. Now add the DNS records below at your domain provider.",
	"removed": "Domain removed. Your shop is still at its AumKeeper address.",
}

// customDomainAllowed reports whether the tier includes a custom domain,
// and whether setup is managed for the owner (domain.CustomDomainAllowed).
func customDomainAllowed(t domain.Tier) (allowed, managed bool) { return domain.CustomDomainAllowed(t) }

// newVerifyToken is 16 random bytes as 32 hex characters.
func newVerifyToken() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// isApex reports whether hostname is a registrable domain itself (two
// labels, or a common two-part public suffix such as co.uk), which needs A
// and AAAA records because DNS does not allow a CNAME there.
func isApex(hostname string) bool {
	labels := strings.Split(hostname, ".")
	if len(labels) <= 2 {
		return true
	}
	if len(labels) == 3 {
		switch labels[1] {
		case "co", "com", "net", "org", "gov", "edu", "ac":
			return len(labels[2]) == 2
		}
	}
	return false
}

func (cfg DomainSettings) records(d customdomain.Domain) []domainRecord {
	recs := []domainRecord{{Type: "TXT", Name: customdomain.VerifyName(d.Hostname), Value: d.VerifyToken}}
	if isApex(d.Hostname) {
		if cfg.IPv4 != "" {
			recs = append(recs, domainRecord{Type: "A", Name: d.Hostname, Value: cfg.IPv4})
		}
		if cfg.IPv6 != "" {
			recs = append(recs, domainRecord{Type: "AAAA", Name: d.Hostname, Value: cfg.IPv6})
		}
	} else if cfg.CNAMETarget != "" {
		recs = append(recs, domainRecord{Type: "CNAME", Name: d.Hostname, Value: cfg.CNAMETarget})
	}
	return recs
}

func (cfg DomainSettings) row(d customdomain.Domain) domainRow {
	r := domainRow{ID: d.ID, Hostname: d.Hostname, Removable: d.Status != customdomain.StatusRemoved}
	switch d.Status {
	case customdomain.StatusActive:
		r.Status, r.StatusClass = "Connected", "connected"
		r.Detail = "Customers can visit your shop at " + d.Hostname + "."
	case customdomain.StatusFailed:
		r.Status, r.StatusClass = "Needs attention", "attention"
		r.Detail = "We could not connect this domain. Check the records below at your domain provider, or remove it and add it again."
		r.Records = cfg.records(d)
	case customdomain.StatusRemoved:
		r.Status, r.StatusClass = "Removed", "removed"
		r.Detail = "This domain no longer shows your shop."
	default: // pending, verified
		r.Status, r.StatusClass = "Pending", "pending"
		if d.Status == customdomain.StatusVerified {
			r.Detail = "We found your records. Your secure certificate is on its way; this usually takes a few minutes."
		} else {
			r.Detail = "Add these records at your domain provider. Changes can take up to a few hours to show; we check automatically."
		}
		r.Records = cfg.records(d)
	}
	return r
}

// NewDomainSettingsHandler serves the "Your domain" page. Only managers of
// the signed-in workspace may use it; changes are same-origin POSTs, and
// the plan and the one-domain limit are checked on the server.
func NewDomainSettingsHandler(cfg DomainSettings) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		acct, ok := AccountFrom(r.Context())
		ws := workspaceID(r)
		if !ok || !acct.CanManageTeam() || ws <= 0 {
			http.Error(w, "Manager access required", http.StatusForbidden)
			return
		}
		view := domainSettingsView{Account: accountBar(acct), SupportEmail: cfg.SupportEmail}
		if cfg.ShopLink != nil {
			link, err := cfg.ShopLink(r.Context(), ws)
			if err != nil {
				log.Printf("❌ shop link workspace=%d: %v", ws, err)
			}
			view.ShopLink = link
		}
		view.Enabled = cfg.Enabled && cfg.Store != nil
		if !view.Enabled {
			if r.Method == http.MethodPost {
				http.Error(w, "Custom domains are coming soon.", http.StatusNotFound)
				return
			}
			renderDomainSettings(w, http.StatusOK, view)
			return
		}
		// Also accepts browsers that send only Origin (Safari before 16.4, #1357).
		if r.Method == http.MethodPost && !httpsec.IsSameOrigin(r) {
			http.Error(w, "Invalid request origin", http.StatusForbidden)
			return
		}
		if cfg.Ents == nil {
			view.PlanUnknown = true
		} else if ent, err := cfg.Ents.For(r.Context(), *acct.Workspace); err != nil {
			log.Printf("❌ entitlement workspace=%d: %v", ws, err)
			view.PlanUnknown = true
		} else {
			view.Allowed, view.Managed = customDomainAllowed(ent.Tier)
		}
		status := http.StatusOK
		if r.Method == http.MethodPost {
			r.Body = http.MaxBytesReader(w, r.Body, 4096)
			if err := r.ParseForm(); err != nil {
				http.Error(w, "Invalid form", http.StatusBadRequest)
				return
			}
			switch r.PostForm.Get("action") {
			case "remove":
				id, err := strconv.ParseInt(r.PostForm.Get("id"), 10, 64)
				if err != nil || id <= 0 {
					http.Error(w, "Invalid domain", http.StatusBadRequest)
					return
				}
				if err := cfg.Store.Remove(r.Context(), ws, id); err != nil {
					if errors.Is(err, customdomain.ErrNotFound) {
						http.Error(w, "Domain not found", http.StatusNotFound)
						return
					}
					log.Printf("❌ remove custom domain workspace=%d: %v", ws, err)
					http.Error(w, "Unable to remove the domain. Please try again.", http.StatusServiceUnavailable)
					return
				}
				http.Redirect(w, r, DomainSettingsPath+"?done=removed", http.StatusSeeOther)
				return
			case "add":
				// Only adding needs the plan; removing is always allowed,
				// so an owner whose plan lapsed can still disconnect (#1069).
				if view.PlanUnknown {
					http.Error(w, "We could not check your plan just now. Please try again.", http.StatusServiceUnavailable)
					return
				}
				if !view.Allowed {
					http.Error(w, "Your own domain is part of Intelligent. See Plans to upgrade.", http.StatusPaymentRequired)
					return
				}
				raw := r.PostForm.Get("hostname")
				view.Value = raw
				msg, code := cfg.add(r.Context(), ws, raw)
				if msg == "" {
					http.Redirect(w, r, DomainSettingsPath+"?done=added", http.StatusSeeOther)
					return
				}
				view.Error, status = msg, code
			default:
				http.Error(w, "Invalid action", http.StatusBadRequest)
				return
			}
		} else {
			view.Notice = domainNotices[r.URL.Query().Get("done")]
		}
		// Listed on every plan, so an owner whose plan lapsed can still see
		// and remove a domain; only adding needs the plan.
		{
			list, err := cfg.Store.ListForWorkspace(r.Context(), ws)
			if err != nil {
				log.Printf("❌ list custom domains workspace=%d: %v", ws, err)
				http.Error(w, "Domain settings are unavailable. Please try again.", http.StatusServiceUnavailable)
				return
			}
			live := 0
			for _, d := range list {
				if d.WorkspaceID != ws { // defence in depth; the store scopes too
					continue
				}
				if domainHoldsSlot(d.Status) {
					live++
				}
				view.Domains = append(view.Domains, cfg.row(d))
			}
			view.CanAdd = view.Allowed && live < maxCustomDomains
		}
		renderDomainSettings(w, status, view)
	})
}

// add validates and saves a domain. It returns a message for the owner and
// a status code when it refuses, or "" on success.
func (cfg DomainSettings) add(ctx context.Context, ws int, raw string) (string, int) {
	host, err := customdomain.Normalize(raw, cfg.Reserved)
	switch {
	case errors.Is(err, customdomain.ErrReserved):
		return "That address belongs to AumKeeper. Enter a domain you own, like yourshop.com.", http.StatusBadRequest
	case err != nil:
		return "Enter a domain like yourshop.com or shop.yourshop.com.", http.StatusBadRequest
	}
	// One domain per storefront, checked here on every add.
	list, err := cfg.Store.ListForWorkspace(ctx, ws)
	if err != nil {
		log.Printf("❌ list custom domains workspace=%d: %v", ws, err)
		return "Domain settings are unavailable. Please try again.", http.StatusServiceUnavailable
	}
	for _, d := range list {
		if d.WorkspaceID == ws && domainHoldsSlot(d.Status) {
			return "Your plan includes one domain per shop. Remove " + d.Hostname + " first to connect a different one.", http.StatusConflict
		}
	}
	token, err := newVerifyToken()
	if err != nil {
		log.Printf("❌ custom domain token workspace=%d: %v", ws, err)
		return "Unable to add the domain. Please try again.", http.StatusServiceUnavailable
	}
	if _, err := cfg.Store.Add(ctx, ws, host, token); err != nil {
		switch {
		case errors.Is(err, customdomain.ErrLimit):
			// A concurrent add won the one-domain slot (the database
			// enforces it).
			return "Your plan includes one domain per shop. Remove your current domain first to connect a different one.", http.StatusConflict
		case errors.Is(err, customdomain.ErrTaken):
			return "That domain is already connected to another shop. If it's yours, contact support.", http.StatusConflict
		case errors.Is(err, customdomain.ErrInvalid):
			return "Enter a domain like yourshop.com or shop.yourshop.com.", http.StatusBadRequest
		case errors.Is(err, customdomain.ErrReserved):
			return "That address belongs to AumKeeper. Enter a domain you own, like yourshop.com.", http.StatusBadRequest
		}
		log.Printf("❌ add custom domain workspace=%d: %v", ws, err)
		return "Unable to add the domain. Please try again.", http.StatusServiceUnavailable
	}
	return "", 0
}

func renderDomainSettings(w http.ResponseWriter, status int, view domainSettingsView) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := commercePages.ExecuteTemplate(w, "domain_settings.html", view); err != nil {
		log.Printf("❌ domain settings template: %v", err)
	}
}

// StorefrontLink returns a ShopLink for DomainSettings: the workspace's
// public shop address on STOREFRONT_BASE_DOMAIN, or under baseURL when
// subdomains are off. It is "" while the workspace has no storefront.
func StorefrontLink(db repository.CommerceDB, shopDomain, baseURL string) func(context.Context, int) (string, error) {
	return func(ctx context.Context, ws int) (string, error) {
		s, err := repository.OwnerStorefront(ctx, db, ws)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && s.Slug == "") {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		return shopAddress(s.Slug, shopDomain, baseURL), nil
	}
}

func shopAddress(slug, shopDomain, baseURL string) string {
	if shopDomain != "" {
		return "https://" + slug + "." + shopDomain + "/shop/" + slug
	}
	return strings.TrimSuffix(baseURL, "/") + "/shop/" + slug
}

// domainHoldsSlot reports whether a domain in status st counts toward the
// one-domain limit. Failed and removed domains don't (#1069), matching the
// database's storefront_domains_one_per_workspace index.
func domainHoldsSlot(st customdomain.Status) bool {
	switch st {
	case customdomain.StatusPending, customdomain.StatusVerified, customdomain.StatusActive:
		return true
	}
	return false
}
