package db

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// TestStagingRegionMatches guards #1059: staging and its database live in
// sjc, production in dfw. Every place that names a region for staging must
// agree with fly.staging.toml, or a staging deploy starts machines far from
// their database. Production keeps the reusable workflow's default.
func TestStagingRegionMatches(t *testing.T) {
	read := func(parts ...string) string {
		raw, err := os.ReadFile(filepath.Join(append([]string{".."}, parts...)...))
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	primary := regexp.MustCompile(`(?m)^primary_region = "([a-z]+)"`)

	staging := primary.FindStringSubmatch(read("fly.staging.toml"))
	if staging == nil || staging[1] != "sjc" {
		t.Fatalf("fly.staging.toml primary_region = %v, want sjc", staging)
	}
	prod := primary.FindStringSubmatch(read("fly.toml"))
	if prod == nil || prod[1] != "dfw" {
		t.Fatalf("fly.toml primary_region = %v, want dfw (production is unchanged)", prod)
	}

	region := regexp.MustCompile(`fly-config: fly\.staging\.toml\s*\n\s*machines: 1\s*\n\s*region: ([a-z]+)`)
	for _, wf := range []string{"ci.yml", "staging.yml"} {
		m := region.FindStringSubmatch(read(".github", "workflows", wf))
		if m == nil || m[1] != staging[1] {
			t.Errorf("%s: staging deploy region = %v, want %s", wf, m, staging[1])
		}
	}

	deploy := read(".github", "workflows", "deploy-fly.yml")
	if !regexp.MustCompile(`region:\s*\n\s*description:[^\n]*\n\s*type: string\s*\n\s*default: ` + prod[1]).MatchString(deploy) {
		t.Errorf("deploy-fly.yml: region input must default to production's %s", prod[1])
	}
	if regexp.MustCompile(`--region [a-z]{3}\b`).MatchString(deploy) {
		t.Error("deploy-fly.yml must not hard-code a region; use inputs.region")
	}

	setup := read("scripts", "staging-setup.sh")
	if !regexp.MustCompile(`REGION="\$\{FLY_REGION:-` + staging[1] + `\}"`).MatchString(setup) {
		t.Errorf("scripts/staging-setup.sh must default to %s", staging[1])
	}
	for _, banned := range []string{"variable set STAGING_ENABLED", "aumkeeper-icy-smoke", "aumkeeper-db ", "-x 8760h"} {
		if regexp.MustCompile(regexp.QuoteMeta(banned)).MatchString(setup) {
			t.Errorf("scripts/staging-setup.sh must not contain %q", banned)
		}
	}
}
