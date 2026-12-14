package config

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
)

// Staging reports whether this process is the staging app (APP_ENV=staging,
// set in fly.staging.toml). Staging must never use production data or
// real payment credentials (#612).
func Staging() bool { return os.Getenv("APP_ENV") == "staging" }

// ProductionDatabaseApps are the Fly apps that hold production data
// (docs/database-recovery.md). Staging refuses to connect to them.
var ProductionDatabaseApps = []string{"aumkeeper-db"}

// CheckStagingDatabase refuses a DATABASE_URL that could be production's:
// any host of a production database app is refused, and the host or the
// database name must contain "staging" (for example the Fly app
// aumkeeper-staging-db, or a database named aumkeeper_staging).
func CheckStagingDatabase(dbURL string) error {
	u, err := url.Parse(strings.TrimSpace(dbURL))
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Host == "" {
		return errors.New("staging needs DATABASE_URL as a postgres:// URL so it can be checked")
	}
	dbName := strings.ToLower(strings.TrimPrefix(u.Path, "/"))
	named := strings.Contains(dbName, "staging")
	for _, hostPort := range strings.Split(u.Host, ",") {
		host := strings.ToLower(hostPort)
		if i := strings.LastIndex(host, ":"); i > strings.LastIndex(host, "]") {
			host = host[:i]
		}
		labels := strings.Split(strings.Trim(host, "[]."), ".")
		for _, app := range ProductionDatabaseApps {
			for _, l := range labels {
				if l == app {
					return fmt.Errorf("staging DATABASE_URL points at the production database app %s", app)
				}
			}
		}
		if strings.Contains(host, "staging") {
			named = true
		}
	}
	if !named {
		return errors.New(`staging DATABASE_URL must name a staging database: its host or database name must contain "staging"`)
	}
	return nil
}

// StagingStripeKey returns key if it is a Stripe test-mode key. Staging
// never takes real payments, so a live key is refused and checkout stays
// off.
func StagingStripeKey(key string) (string, error) {
	key = strings.TrimSpace(key)
	if key == "" || strings.HasPrefix(key, "sk_test_") || strings.HasPrefix(key, "rk_test_") {
		return key, nil
	}
	return "", errors.New("staging only accepts a Stripe test-mode key (sk_test_…); checkout is disabled")
}
