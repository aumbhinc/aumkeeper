package config

import "testing"

func TestCheckStagingDatabase(t *testing.T) {
	for url, ok := range map[string]bool{
		"postgres://u:p@aumkeeper-staging-db.flycast:5432/aumkeeper?sslmode=disable": true,
		"postgres://u:p@db.example.com:5432/aumkeeper_staging":                       true,
		"postgresql://u:p@[::1]:5432/app_staging":                                    true,
		// Production's database app, however it is addressed.
		"postgres://u:p@aumkeeper-db.flycast:5432/aumkeeper_staging":          false,
		"postgres://u:p@aumkeeper-db.internal:5432/staging":                   false,
		"postgres://u:p@top1.nearest.of.aumkeeper-db.internal:5432/x_staging": false,
		"postgres://u:p@aumkeeper-staging-db.flycast,aumkeeper-db.flycast/x":  false,
		"postgres://u:p@AUMKEEPER-DB.FLYCAST:5432/staging":                    false,
		// Nothing says staging.
		"postgres://u:p@db.example.com:5432/aumkeeper": false,
		// Not a URL, so it cannot be checked.
		"host=aumkeeper-staging-db dbname=staging": false,
		"": false,
	} {
		if err := CheckStagingDatabase(url); (err == nil) != ok {
			t.Errorf("CheckStagingDatabase(%q) = %v, want ok=%v", url, err, ok)
		}
	}
}

func TestStagingStripeKey(t *testing.T) {
	for key, ok := range map[string]bool{"": true, "sk_test_abc": true, "rk_test_abc": true, "sk_live_abc": false, "rk_live_abc": false, "abc": false} {
		got, err := StagingStripeKey(key)
		if (err == nil) != ok || (ok && got != key) || (!ok && got != "") {
			t.Errorf("StagingStripeKey(%q) = %q, %v", key, got, err)
		}
	}
}

func TestStaging(t *testing.T) {
	t.Setenv("APP_ENV", "staging")
	if !Staging() {
		t.Fatal("APP_ENV=staging is staging")
	}
	t.Setenv("APP_ENV", "")
	if Staging() {
		t.Fatal("production is not staging")
	}
}
