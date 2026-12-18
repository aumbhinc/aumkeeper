package main

import (
	"context"
	"log"
	"net"
	"os"
	"strings"

	"aumkeeper/internal/customdomain"
	"aumkeeper/internal/customdomain/verify"
	"aumkeeper/internal/flycerts"
	"aumkeeper/internal/repository"
	"aumkeeper/internal/services"

	"github.com/jackc/pgx/v5/pgxpool"
)

// customDomainsEnabled reports whether shop owners' own domains are on
// (epic #1061). Off by default; see docs/custom-domains.md.
func customDomainsEnabled() bool { return os.Getenv("CUSTOM_DOMAINS_ENABLED") == "true" }

// newDomainChecker returns the background checker that verifies ownership
// and manages certificates (#1055), or nil when custom domains are off or
// the Fly credentials are missing. Every step is idempotent, so running it
// on more than one machine only repeats checks.
func newDomainChecker(pool *pgxpool.Pool) *verify.Checker {
	if !customDomainsEnabled() || pool == nil {
		return nil
	}
	certs := flyCertsFromEnv()
	if certs == nil {
		log.Println("custom domains: FLY_APP_NAME or FLY_API_TOKEN missing; domain checks are off")
		return nil
	}
	app := os.Getenv("FLY_APP_NAME")
	target := strings.TrimSpace(os.Getenv("CUSTOM_DOMAIN_CNAME_TARGET"))
	if target == "" {
		target = app + ".fly.dev"
	}
	var ips []string
	for _, k := range []string{"CUSTOM_DOMAIN_IPV4", "CUSTOM_DOMAIN_IPV6"} {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			ips = append(ips, v)
		}
	}
	return &verify.Checker{
		Store:       repository.NewStorefrontDomains(pool),
		Entitled:    customDomainPlans(pool).AllowsCustomDomain,
		Certs:       certs,
		Resolver:    net.DefaultResolver,
		CNAMETarget: target,
		AllowedIPs:  ips,
	}
}

// flyCertsFromEnv returns the Fly certificate client, or nil without
// FLY_APP_NAME (set by Fly on every machine) and the FLY_API_TOKEN secret.
func flyCertsFromEnv() *flycerts.Client {
	app, token := os.Getenv("FLY_APP_NAME"), os.Getenv("FLY_API_TOKEN")
	if app == "" || token == "" {
		return nil
	}
	return flycerts.New(app, token, nil)
}

// newDomainStore returns the store behind the "Your domain" page, or nil
// (the page then shows the coming-soon notice) when custom domains are off.
func newDomainStore(pool *pgxpool.Pool) customdomain.Store {
	if !customDomainsEnabled() || pool == nil {
		return nil
	}
	store := repository.NewStorefrontDomains(pool)
	if certs := flyCertsFromEnv(); certs != nil {
		return certCleaningStore{Store: store, certs: certs}
	}
	return store
}

// certCleaningStore also deletes a domain's certificate when its owner
// removes it, so removed domains stop costing money and can't be served.
type certCleaningStore struct {
	customdomain.Store
	certs customdomain.CertIssuer
}

func (s certCleaningStore) Remove(ctx context.Context, workspaceID int, id int64) error {
	// Only a domain that held its hostname (verified or active) can own
	// the certificate. Several shops may be pending on one hostname, so
	// removing a pending or failed claim must never delete the real
	// owner's certificate (#1058 re-review, B1).
	var host string
	if domains, err := s.Store.ListForWorkspace(ctx, workspaceID); err == nil {
		for _, d := range domains {
			if d.ID == id && ownsCertificate(d.Status) {
				host = d.Hostname
			}
		}
	}
	if err := s.Store.Remove(ctx, workspaceID, id); err != nil {
		return err
	}
	if host != "" {
		if err := s.certs.Delete(ctx, host); err != nil {
			log.Printf("custom domain %d: certificate not removed; remove it with fly certs remove: %v", id, err)
		}
	}
	return nil
}

// customDomainPlans reads whether a workspace's plan includes its own domain.
func customDomainPlans(pool *pgxpool.Pool) services.CustomDomainPlans {
	repos := repository.New(pool)
	return services.CustomDomainPlans{
		Subs: repository.NewSubscriptionRepository(repos),
		Ents: services.NewEntitlementService(repository.NewEntitlementRepository(repos)),
	}
}

// activeHoster finds the shop and workspace served at a custom hostname
// (repository.StorefrontDomains.ActiveHost).
type activeHoster interface {
	ActiveHost(ctx context.Context, hostname string) (slug string, workspaceID int, ok bool, err error)
}

// entitledHostLookup serves a custom domain only while its workspace's plan
// includes one (#1069): a lapsed plan stops serving within the lookup cache
// time, before the background checker disconnects the domain. A plan that
// can't be read is an error, so the host answers 503 rather than serving.
func entitledHostLookup(hosts activeHoster, allowed func(ctx context.Context, workspaceID int) (bool, error)) customHostLookup {
	return func(ctx context.Context, host string) (string, bool, error) {
		slug, ws, ok, err := hosts.ActiveHost(ctx, host)
		if err != nil || !ok {
			return "", false, err
		}
		allow, err := allowed(ctx, ws)
		if err != nil {
			return "", false, err
		}
		if !allow {
			return "", false, nil
		}
		return slug, true, nil
	}
}

// ownsCertificate reports whether a domain in status st holds its hostname
// and so may own its Fly certificate: only one shop at a time can be
// verified or active on a hostname (storefront_domains_hostname_proven).
func ownsCertificate(st customdomain.Status) bool {
	return st == customdomain.StatusVerified || st == customdomain.StatusActive
}
