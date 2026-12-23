// Package customdomain holds the shared contract for shop owners' own domains
// (epic #1061). Each part is implemented in its own issue:
//
//	Store      internal/repository            #1053
//	CertIssuer internal/flycerts              #1054
//	Checker    internal/customdomain/verify   #1055
//	routing    cmd/myapp/storefront_routes.go #1056
//	settings   api/handlers                   #1057
package customdomain

import (
	"context"
	"errors"
	"strings"
	"time"
)

// Status is where a connected domain is in its life.
type Status string

const (
	StatusPending  Status = "pending"  // waiting for the owner's DNS records
	StatusVerified Status = "verified" // TXT proof seen; certificate requested
	StatusActive   Status = "active"   // certificate issued; serving the shop
	StatusFailed   Status = "failed"   // gave up; LastError says why
	StatusRemoved  Status = "removed"  // owner removed it, or proof was lost
)

// Domain is one hostname connected to one workspace's storefront.
type Domain struct {
	ID            int64
	WorkspaceID   int
	Hostname      string // normalized, see Normalize
	Status        Status
	VerifyToken   string // value of the TXT record at VerifyName(Hostname)
	FlyCertID     string
	LastError     string
	LastCheckedAt *time.Time
	ActivatedAt   *time.Time
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

var (
	ErrInvalid  = errors.New("customdomain: invalid hostname")
	ErrReserved = errors.New("customdomain: hostname belongs to AumKeeper")
	ErrTaken    = errors.New("customdomain: hostname is connected to another shop")
	ErrNotFound = errors.New("customdomain: not found")
	// ErrLimit: the workspace already has a live domain (one per storefront).
	ErrLimit = errors.New("customdomain: the plan's domain limit is reached")
)

// Store persists domains. Every method except ActiveSlug and DueForCheck is
// scoped to a workspace. Implemented in internal/repository (#1053).
type Store interface {
	// Add saves hostname as pending for workspaceID. ErrTaken if another
	// workspace has proven it (verified or active); ErrLimit if workspaceID
	// already has a different live domain. Pending claims never block.
	Add(ctx context.Context, workspaceID int, hostname, verifyToken string) (Domain, error)
	ListForWorkspace(ctx context.Context, workspaceID int) ([]Domain, error)
	// Remove marks the domain removed. ErrNotFound if it is not workspaceID's.
	Remove(ctx context.Context, workspaceID int, id int64) error
	// DueForCheck returns pending and verified domains not checked in the
	// last minute, and active domains not checked in the last hour.
	DueForCheck(ctx context.Context, limit int) ([]Domain, error)
	// SetStatus records a check result and sets LastCheckedAt to now.
	// ErrTaken if moving to verified or active would hold a hostname another
	// workspace has already proven.
	SetStatus(ctx context.Context, id int64, s Status, flyCertID, lastError string) error
	// ActiveSlug returns the enabled storefront slug served at hostname.
	ActiveSlug(ctx context.Context, hostname string) (slug string, ok bool, err error)
}

// CertStatus is Fly's view of a hostname's certificate.
type CertStatus struct {
	Issued bool
	Detail string // human-readable reason when not issued
}

// CertIssuer manages TLS certificates. Implemented by internal/flycerts (#1054).
type CertIssuer interface {
	Add(ctx context.Context, hostname string) (certID string, err error)
	Status(ctx context.Context, hostname string) (CertStatus, error)
	Delete(ctx context.Context, hostname string) error
}

// Resolver is the DNS lookups verification needs; *net.Resolver satisfies it.
type Resolver interface {
	LookupTXT(ctx context.Context, name string) ([]string, error)
	LookupCNAME(ctx context.Context, host string) (string, error)
	LookupHost(ctx context.Context, host string) ([]string, error)
}

// VerifyName is the TXT record name that proves ownership of hostname.
func VerifyName(hostname string) string { return "_aumkeeper." + hostname }

// Normalize lowercases raw, strips a scheme, path, port and trailing dot, and
// checks it is an ASCII DNS name with at least two labels. Internationalized
// names must be entered in punycode (xn--). reservedSuffixes are AumKeeper's
// own domains; the name or any subdomain of one is ErrReserved.
func Normalize(raw string, reservedSuffixes []string) (string, error) {
	h := strings.ToLower(strings.TrimSpace(raw))
	for _, p := range []string{"https://", "http://"} {
		h = strings.TrimPrefix(h, p)
	}
	if i := strings.IndexAny(h, "/?#"); i >= 0 {
		h = h[:i]
	}
	if i := strings.LastIndexByte(h, ':'); i >= 0 {
		h = h[:i]
	}
	h = strings.TrimSuffix(h, ".")
	if len(h) == 0 || len(h) > 253 || !strings.Contains(h, ".") {
		return "", ErrInvalid
	}
	labels := strings.Split(h, ".")
	for _, l := range labels {
		if len(l) == 0 || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return "", ErrInvalid
		}
		for i := 0; i < len(l); i++ {
			c := l[i]
			if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
				return "", ErrInvalid
			}
		}
	}
	// A numeric final label means an IP address or nonsense.
	if last := labels[len(labels)-1]; strings.Trim(last, "0123456789") == "" {
		return "", ErrInvalid
	}
	builtin := []string{"localhost", "fly.dev", "internal", "local"}
	for _, s := range append(builtin, reservedSuffixes...) {
		s = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(s)), ".")
		if s != "" && (h == s || strings.HasSuffix(h, "."+s)) {
			return "", ErrReserved
		}
	}
	return h, nil
}
