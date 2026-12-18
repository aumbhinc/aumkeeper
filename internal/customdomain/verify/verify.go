// Package verify checks shop owners' custom domains in the background
// (#1055, epic #1061). Each run takes the domains that are due from the
// Store and moves them along their life:
//
//	pending  -> verified  TXT proof and routing seen; certificate requested
//	pending  -> failed    no proof within PendingTimeout of CreatedAt
//	verified -> active    the certificate is issued
//	pending  -> failed    another workspace proved the hostname first
//	verified -> failed    no certificate within PendingTimeout of CreatedAt
//	active   -> removed   proof or routing is gone; the certificate is
//	                      deleted so nobody else can take the hostname over
//	any live -> removed   the workspace's plan no longer includes a custom
//	                      domain; the certificate is deleted (#1069)
//
// Every run is capped, and LastError always holds a reason an owner can
// read. Tokens and DNS answers are never logged.
package verify

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net"
	"strings"
	"time"

	"aumkeeper/internal/customdomain"
)

const (
	// DefaultPendingTimeout is how long a pending domain waits for its DNS
	// records before it is marked failed.
	DefaultPendingTimeout = 72 * time.Hour
	// DefaultMaxPerRun caps the domains checked by one RunOnce call.
	DefaultMaxPerRun = 50
	// checkTimeout bounds the DNS and certificate calls for one domain.
	checkTimeout = 20 * time.Second
)

// Messages written to LastError. They are shown to shop owners.
const (
	MsgTXTMissing     = "TXT record not found yet"
	MsgTXTWrong       = "TXT record found but it does not contain this domain's verification code"
	MsgRoutingMissing = "TXT record found; waiting for the CNAME or A/AAAA record to point to AumKeeper"
	MsgDNSUnavailable = "DNS lookup failed; will try again"
	MsgCertRequest    = "could not request the certificate yet; will try again"
	MsgCertStatus     = "could not read the certificate status yet; will try again"
	MsgCertPending    = "waiting for the certificate to be issued"
	MsgTimedOut       = "DNS records were not found within the time allowed; remove the domain and add it again to retry"
	MsgProofLost      = "the domain's TXT record or routing no longer points to AumKeeper, so the domain was disconnected"
	MsgTakenByOther   = "this domain is already connected to another shop"
	MsgCertTimedOut   = "the certificate was not issued within the time allowed; remove the domain and add it again to retry"
	MsgPlanEnded      = "your plan no longer includes a custom domain, so the domain was disconnected; add it again after upgrading"
)

// NewToken returns a fresh verification token: 16 random bytes as 32
// lowercase hex characters.
func NewToken() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("custom domain token: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// Checker verifies domains. Store, Certs and Resolver are required, and
// so is at least one of CNAMETarget or AllowedIPs.
type Checker struct {
	Store    customdomain.Store
	Certs    customdomain.CertIssuer
	Resolver customdomain.Resolver

	// CNAMETarget is the hostname owners point a CNAME at, e.g.
	// "aumkeeper.fly.dev". Compared without case or trailing dot.
	CNAMETarget string
	// AllowedIPs are the app's own A/AAAA addresses, for apex domains that
	// cannot use a CNAME.
	AllowedIPs []string

	// Entitled reports whether the workspace's plan includes a custom
	// domain now. Nil skips the check. An error leaves the domain as it is.
	Entitled func(ctx context.Context, workspaceID int) (bool, error)

	PendingTimeout time.Duration // default DefaultPendingTimeout
	MaxPerRun      int           // default DefaultMaxPerRun
	Now            func() time.Time
}

func (c *Checker) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Checker) pendingTimeout() time.Duration {
	if c.PendingTimeout > 0 {
		return c.PendingTimeout
	}
	return DefaultPendingTimeout
}

// Result counts what one run did.
type Result struct {
	Checked   int
	Verified  int
	Activated int
	Failed    int
	Removed   int
	Errors    int
}

// proof is the outcome of the DNS checks for one hostname.
type proof int

const (
	proofOK         proof = iota
	proofTXTMissing       // no TXT record at all
	proofTXTWrong         // TXT records, none with the token
	proofNoRouting        // TXT fine, CNAME/A not pointing at us
	proofUnknown          // lookup failed for a reason other than "no such record"
)

func (p proof) message() string {
	switch p {
	case proofTXTMissing:
		return MsgTXTMissing
	case proofTXTWrong:
		return MsgTXTWrong
	case proofNoRouting:
		return MsgRoutingMissing
	case proofUnknown:
		return MsgDNSUnavailable
	}
	return ""
}

// isNotFound reports whether err means the record does not exist (as
// opposed to a timeout or server failure, which says nothing).
func isNotFound(err error) bool {
	var dnsErr *net.DNSError
	return errors.As(err, &dnsErr) && dnsErr.IsNotFound
}

func normHost(h string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(h)), ".")
}

// checkProof looks up the TXT proof and the routing for d.
func (c *Checker) checkProof(ctx context.Context, d customdomain.Domain) proof {
	txts, err := c.Resolver.LookupTXT(ctx, customdomain.VerifyName(d.Hostname))
	if err != nil && !isNotFound(err) {
		return proofUnknown
	}
	if len(txts) == 0 {
		return proofTXTMissing
	}
	found := false
	for _, t := range txts {
		if d.VerifyToken != "" && strings.TrimSpace(t) == d.VerifyToken {
			found = true
			break
		}
	}
	if !found {
		return proofTXTWrong
	}
	return c.checkRouting(ctx, d.Hostname)
}

// checkRouting accepts a CNAME to CNAMETarget, or a host whose addresses
// are all in AllowedIPs.
func (c *Checker) checkRouting(ctx context.Context, host string) proof {
	unknown := false
	if target := normHost(c.CNAMETarget); target != "" {
		cname, err := c.Resolver.LookupCNAME(ctx, host)
		switch {
		case err == nil && normHost(cname) == target:
			return proofOK
		case err != nil && !isNotFound(err):
			unknown = true
		}
	}
	if len(c.AllowedIPs) > 0 {
		allowed := map[string]bool{}
		for _, s := range c.AllowedIPs {
			if ip := net.ParseIP(strings.TrimSpace(s)); ip != nil {
				allowed[ip.String()] = true
			}
		}
		addrs, err := c.Resolver.LookupHost(ctx, host)
		if err != nil && !isNotFound(err) {
			unknown = true
		} else if len(addrs) > 0 {
			all := true
			for _, a := range addrs {
				ip := net.ParseIP(a)
				if ip == nil || !allowed[ip.String()] {
					all = false
					break
				}
			}
			if all {
				return proofOK
			}
		}
	}
	if unknown {
		return proofUnknown
	}
	return proofNoRouting
}

// CheckOne checks one domain and records the outcome with SetStatus. It
// returns the new status. Domains that are failed or removed are left
// alone. An error means the outcome could not be recorded or a call to Fly
// failed; the domain is retried on a later run.
func (c *Checker) CheckOne(ctx context.Context, d customdomain.Domain) (customdomain.Status, error) {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	switch d.Status {
	case customdomain.StatusPending, customdomain.StatusVerified, customdomain.StatusActive:
		if c.Entitled != nil {
			ok, err := c.Entitled(ctx, d.WorkspaceID)
			if err != nil {
				return d.Status, fmt.Errorf("custom domain %d: plan check: %w", d.ID, err)
			}
			if !ok {
				return c.release(ctx, d, MsgPlanEnded)
			}
		}
	}
	switch d.Status {
	case customdomain.StatusPending:
		return c.checkPending(ctx, d)
	case customdomain.StatusVerified:
		return c.checkVerified(ctx, d)
	case customdomain.StatusActive:
		return c.checkActive(ctx, d)
	}
	return d.Status, nil
}

func (c *Checker) set(ctx context.Context, d customdomain.Domain, s customdomain.Status, certID, msg string) (customdomain.Status, error) {
	if err := c.Store.SetStatus(ctx, d.ID, s, certID, msg); err != nil {
		return d.Status, fmt.Errorf("custom domain %d: set %s: %w", d.ID, s, err)
	}
	return s, nil
}

func (c *Checker) checkPending(ctx context.Context, d customdomain.Domain) (customdomain.Status, error) {
	p := c.checkProof(ctx, d)
	if p != proofOK {
		if !d.CreatedAt.IsZero() && c.now().Sub(d.CreatedAt) >= c.pendingTimeout() {
			return c.set(ctx, d, customdomain.StatusFailed, d.FlyCertID, MsgTimedOut+" (last check: "+p.message()+")")
		}
		return c.set(ctx, d, customdomain.StatusPending, d.FlyCertID, p.message())
	}
	// Claim the hostname before asking for a certificate: the database
	// lets only one workspace hold a proven hostname.
	if _, err := c.set(ctx, d, customdomain.StatusVerified, "", MsgCertPending); err != nil {
		if errors.Is(err, customdomain.ErrTaken) {
			return c.set(ctx, d, customdomain.StatusFailed, "", MsgTakenByOther)
		}
		return d.Status, err
	}
	certID, err := c.Certs.Add(ctx, d.Hostname)
	if err != nil {
		if _, serr := c.set(ctx, d, customdomain.StatusPending, d.FlyCertID, MsgCertRequest); serr != nil {
			return d.Status, serr
		}
		return customdomain.StatusPending, fmt.Errorf("custom domain %d: request certificate: %w", d.ID, err)
	}
	return c.set(ctx, d, customdomain.StatusVerified, certID, MsgCertPending)
}

func (c *Checker) checkVerified(ctx context.Context, d customdomain.Domain) (customdomain.Status, error) {
	st, err := c.Certs.Status(ctx, d.Hostname)
	if err != nil {
		if _, serr := c.set(ctx, d, customdomain.StatusVerified, d.FlyCertID, MsgCertStatus); serr != nil {
			return d.Status, serr
		}
		return customdomain.StatusVerified, fmt.Errorf("custom domain %d: certificate status: %w", d.ID, err)
	}
	if st.Issued {
		return c.set(ctx, d, customdomain.StatusActive, d.FlyCertID, "")
	}
	if !d.CreatedAt.IsZero() && c.now().Sub(d.CreatedAt) >= c.pendingTimeout() {
		delErr := c.Certs.Delete(ctx, d.Hostname)
		s, err := c.set(ctx, d, customdomain.StatusFailed, d.FlyCertID, MsgCertTimedOut)
		if err == nil && delErr != nil {
			err = fmt.Errorf("custom domain %d: delete certificate: %w", d.ID, delErr)
		}
		return s, err
	}
	msg := MsgCertPending
	if detail := strings.TrimSpace(st.Detail); detail != "" {
		msg += ": " + detail
	}
	return c.set(ctx, d, customdomain.StatusVerified, d.FlyCertID, msg)
}

func (c *Checker) checkActive(ctx context.Context, d customdomain.Domain) (customdomain.Status, error) {
	p := c.checkProof(ctx, d)
	switch p {
	case proofOK:
		return c.set(ctx, d, customdomain.StatusActive, d.FlyCertID, "")
	case proofUnknown:
		// A DNS outage proves nothing; keep serving and retry later.
		return c.set(ctx, d, customdomain.StatusActive, d.FlyCertID, MsgDNSUnavailable)
	}
	// The proof is gone: stop serving first by marking removed, even if
	// Fly cannot delete the certificate right now, so a new owner of the
	// hostname can never be served this shop.
	reason := MsgProofLost + " (" + p.message() + ")"
	delErr := c.Certs.Delete(ctx, d.Hostname)
	s, err := c.set(ctx, d, customdomain.StatusRemoved, d.FlyCertID, reason)
	if err != nil {
		return s, err
	}
	if delErr != nil {
		return s, fmt.Errorf("custom domain %d: delete certificate: %w", d.ID, delErr)
	}
	return s, nil
}

// RunOnce checks up to limit due domains (MaxPerRun when limit <= 0). It
// keeps going past errors and returns the first one.
func (c *Checker) RunOnce(ctx context.Context, limit int) (Result, error) {
	var res Result
	if limit <= 0 {
		limit = c.MaxPerRun
	}
	if limit <= 0 {
		limit = DefaultMaxPerRun
	}
	due, err := c.Store.DueForCheck(ctx, limit)
	if err != nil {
		return res, fmt.Errorf("custom domain check: %w", err)
	}
	var first error
	for _, d := range due {
		if ctx.Err() != nil {
			if first == nil {
				first = ctx.Err()
			}
			break
		}
		res.Checked++
		s, err := c.CheckOne(ctx, d)
		if err != nil {
			res.Errors++
			if first == nil {
				first = err
			}
		}
		if s == d.Status {
			continue
		}
		switch s {
		case customdomain.StatusVerified:
			res.Verified++
		case customdomain.StatusActive:
			res.Activated++
		case customdomain.StatusFailed:
			res.Failed++
		case customdomain.StatusRemoved:
			res.Removed++
			log.Printf("⚠️ custom domain %d (workspace %d) disconnected: proof lost", d.ID, d.WorkspaceID)
		}
	}
	if res.Verified+res.Activated+res.Failed+res.Removed+res.Errors > 0 {
		log.Printf("custom domain check: checked=%d verified=%d activated=%d failed=%d removed=%d errors=%d",
			res.Checked, res.Verified, res.Activated, res.Failed, res.Removed, res.Errors)
	}
	return res, first
}

// Run calls RunOnce at once and then every interval, until ctx ends.
func (c *Checker) Run(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = time.Minute
	}
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		runCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		if _, err := c.RunOnce(runCtx, 0); err != nil && ctx.Err() == nil {
			log.Printf("❌ custom domain check: %v", err)
		}
		cancel()
		timer.Reset(interval)
	}
}

// release disconnects a live domain: it is marked removed first, so it stops
// serving even if Fly cannot delete the certificate right now, and the
// certificate is deleted only when this domain held the hostname.
func (c *Checker) release(ctx context.Context, d customdomain.Domain, reason string) (customdomain.Status, error) {
	s, err := c.set(ctx, d, customdomain.StatusRemoved, d.FlyCertID, reason)
	if err != nil {
		return s, err
	}
	// Only a verified or active domain holds its hostname, so only it can
	// own the certificate; a pending claim must never delete another
	// shop's certificate for the same hostname.
	if d.Status != customdomain.StatusVerified && d.Status != customdomain.StatusActive {
		return s, nil
	}
	if delErr := c.Certs.Delete(ctx, d.Hostname); delErr != nil {
		return s, fmt.Errorf("custom domain %d: delete certificate: %w", d.ID, delErr)
	}
	return s, nil
}
