package db

import (
	"testing"
	"time"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestPoolConfigDefaults(t *testing.T) {
	cfg, err := PoolConfig("postgres://u:p@localhost:5432/app", env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MaxConns != DefaultMaxConns || cfg.MinConns != 1 || cfg.MaxConnIdleTime != 5*time.Minute ||
		cfg.HealthCheckPeriod != 30*time.Second || cfg.ConnConfig.ConnectTimeout != 5*time.Second {
		t.Errorf("pool %+v", cfg)
	}
	p := cfg.ConnConfig.RuntimeParams
	if p["statement_timeout"] != "15s" || p["idle_in_transaction_session_timeout"] != "60s" || p["application_name"] != "aumkeeper" {
		t.Errorf("params %v", p)
	}
}

func TestPoolConfigOverrides(t *testing.T) {
	cfg, err := PoolConfig("postgres://u:p@localhost/app", env(map[string]string{"DB_MAX_CONNS": "25", "DB_STATEMENT_TIMEOUT": "30s"}))
	if err != nil || cfg.MaxConns != 25 || cfg.ConnConfig.RuntimeParams["statement_timeout"] != "30s" {
		t.Fatalf("env overrides: %v %+v", err, cfg)
	}
	// What's in the URL wins over defaults and env.
	cfg, err = PoolConfig("postgres://u:p@localhost/app?pool_max_conns=3&statement_timeout=5000",
		env(map[string]string{"DB_MAX_CONNS": "25", "DB_STATEMENT_TIMEOUT": "30s"}))
	if err != nil || cfg.MaxConns != 3 || cfg.ConnConfig.RuntimeParams["statement_timeout"] != "5000" {
		t.Fatalf("URL wins: %v %d %v", err, cfg.MaxConns, cfg.ConnConfig.RuntimeParams)
	}
	for _, bad := range []map[string]string{{"DB_MAX_CONNS": "lots"}, {"DB_MAX_CONNS": "0"}, {"DB_STATEMENT_TIMEOUT": "soon"}} {
		if _, err := PoolConfig("postgres://u:p@localhost/app", env(bad)); err == nil {
			t.Errorf("%v should be rejected", bad)
		}
	}
	if _, err := PoolConfig("::not a url", env(nil)); err == nil {
		t.Error("bad URL")
	}
}
