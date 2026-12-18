package main

import (
	"log"
	"net"
	"os"
	"strings"

	"aumkeeper/internal/customdomain/verify"
	"aumkeeper/internal/flycerts"
	"aumkeeper/internal/repository"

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
	app, token := os.Getenv("FLY_APP_NAME"), os.Getenv("FLY_API_TOKEN")
	if app == "" || token == "" {
		log.Println("custom domains: FLY_APP_NAME or FLY_API_TOKEN missing; domain checks are off")
		return nil
	}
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
		Certs:       flycerts.New(app, token, nil),
		Resolver:    net.DefaultResolver,
		CNAMETarget: target,
		AllowedIPs:  ips,
	}
}
