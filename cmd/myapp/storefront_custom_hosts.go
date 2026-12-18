package main

import (
	"context"
	"sync"
	"time"

	"aumkeeper/internal/customdomain"
)

// customHostLookup finds the storefront slug served at a shop owner's own
// hostname. customdomain.Store.ActiveSlug satisfies it.
type customHostLookup func(ctx context.Context, host string) (slug string, ok bool, err error)

const (
	customHostHitTTL   = 30 * time.Second
	customHostMissTTL  = 10 * time.Second
	customHostCacheMax = 4096
)

// customHosts caches lookups briefly so every page view does not query the
// database. Errors are never cached. A removed domain stops serving within
// customHostHitTTL.
type customHosts struct {
	lookup customHostLookup
	now    func() time.Time

	mu      sync.Mutex
	entries map[string]customHostEntry
}

type customHostEntry struct {
	slug    string
	ok      bool
	expires time.Time
}

func newCustomHosts(lookup customHostLookup) *customHosts {
	return &customHosts{lookup: lookup, now: time.Now, entries: map[string]customHostEntry{}}
}

func (c *customHosts) resolve(ctx context.Context, host string) (string, bool, error) {
	now := c.now()
	c.mu.Lock()
	e, found := c.entries[host]
	c.mu.Unlock()
	if found && now.Before(e.expires) {
		return e.slug, e.ok, nil
	}
	slug, ok, err := c.lookup(ctx, host)
	if err != nil {
		return "", false, err
	}
	ttl := customHostMissTTL
	if ok {
		ttl = customHostHitTTL
	} else {
		slug = ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.entries) >= customHostCacheMax {
		for h, old := range c.entries {
			if !now.Before(old.expires) {
				delete(c.entries, h)
			}
		}
		if len(c.entries) >= customHostCacheMax {
			// Still full of live entries (for example a flood of random
			// hostnames): start over rather than grow without bound.
			c.entries = map[string]customHostEntry{}
		}
	}
	c.entries[host] = customHostEntry{slug: slug, ok: ok, expires: now.Add(ttl)}
	return slug, ok, nil
}

// withCustomHosts serves shop owners' own domains through lookup. A nil
// lookup leaves custom domains off.
func (hosts storefrontHosts) withCustomHosts(lookup customHostLookup) storefrontHosts {
	if lookup != nil {
		hosts.custom = newCustomHosts(lookup)
	}
	return hosts
}

// customHostCandidate reports whether host could be a shop owner's domain:
// a DNS name that is not AumKeeper's own (app host, storefront domain),
// localhost, an IP address or a fly.dev or internal name. Anything else
// keeps its existing behaviour, so health checks by IP or on the fly.dev
// name still reach the app.
func (hosts storefrontHosts) customHostCandidate(host string) bool {
	if hosts.custom == nil || host == "" || host == hosts.app {
		return false
	}
	reserved := []string{hosts.app}
	if hosts.shopDomain != "" {
		reserved = append(reserved, hosts.shopDomain)
	}
	normalized, err := customdomain.Normalize(host, reserved)
	return err == nil && normalized == host
}
