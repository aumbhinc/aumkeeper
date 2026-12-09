package db

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Pool defaults (#190). Each can be overridden by environment variable,
// and anything already in DATABASE_URL (pool_max_conns=…,
// statement_timeout=…) wins over both.
const (
	// DefaultMaxConns per app machine. pgx's own default is max(4, CPUs),
	// which is only 4 on a one-CPU machine: a handful of slow pages could
	// make every other request wait for a connection.
	DefaultMaxConns = 10
	// DefaultStatementTimeout stops a runaway query from tying up a
	// connection (and the request waiting on it) indefinitely.
	DefaultStatementTimeout = "15s"
	// DefaultIdleInTxTimeout ends a transaction left open by a stuck
	// request, so its locks are released.
	DefaultIdleInTxTimeout = "60s"
)

// PoolConfig builds the pgx pool settings for dbURL. getenv reads
// DB_MAX_CONNS and DB_STATEMENT_TIMEOUT (os.Getenv in production).
func PoolConfig(dbURL string, getenv func(string) string) (*pgxpool.Config, error) {
	cfg, err := pgxpool.ParseConfig(dbURL)
	if err != nil {
		return nil, err
	}
	explicit := func(key string) bool { return strings.Contains(dbURL, key+"=") }

	if !explicit("pool_max_conns") {
		cfg.MaxConns = DefaultMaxConns
		if v := strings.TrimSpace(getenv("DB_MAX_CONNS")); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 || n > 500 {
				return nil, fmt.Errorf("DB_MAX_CONNS must be a number from 1 to 500, got %q", v)
			}
			cfg.MaxConns = int32(n)
		}
	}
	if !explicit("pool_min_conns") {
		cfg.MinConns = 1 // keep one warm so the first request after a quiet spell isn't slow
	}
	if !explicit("pool_max_conn_lifetime") {
		cfg.MaxConnLifetime = 30 * time.Minute
		cfg.MaxConnLifetimeJitter = 5 * time.Minute
	}
	if !explicit("pool_max_conn_idle_time") {
		cfg.MaxConnIdleTime = 5 * time.Minute
	}
	if !explicit("pool_health_check_period") {
		cfg.HealthCheckPeriod = 30 * time.Second
	}
	if !explicit("connect_timeout") {
		cfg.ConnConfig.ConnectTimeout = 5 * time.Second
	}

	params := cfg.ConnConfig.RuntimeParams
	if params == nil {
		params = map[string]string{}
		cfg.ConnConfig.RuntimeParams = params
	}
	if _, ok := params["statement_timeout"]; !ok {
		v := strings.TrimSpace(getenv("DB_STATEMENT_TIMEOUT"))
		if v == "" {
			v = DefaultStatementTimeout
		}
		if _, err := time.ParseDuration(v); err != nil && v != "0" {
			return nil, fmt.Errorf("DB_STATEMENT_TIMEOUT must be a duration like 15s, got %q", v)
		}
		params["statement_timeout"] = v
	}
	if _, ok := params["idle_in_transaction_session_timeout"]; !ok {
		params["idle_in_transaction_session_timeout"] = DefaultIdleInTxTimeout
	}
	if _, ok := params["application_name"]; !ok {
		params["application_name"] = "aumkeeper"
	}
	return cfg, nil
}
