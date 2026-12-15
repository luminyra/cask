package cask

import (
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"time"

	"github.com/luminyra/veto"
)

// PoolConfig sizes a connection pool. Its tags let github.com/luminyra/conf
// and TOML decoders fill it; nest it in a service's configuration under
// env:"DATABASE" to read DATABASE_URL, DATABASE_MAX_OPEN_CONNS and so on.
//
// A zero size or duration means its default, the same whether the config
// was loaded with conf or written in code. A negative one turns its limit
// off.
type PoolConfig struct {
	// URL is the data source name the driver opens, such as
	// postgres://user:password@host/db. It is secret: it usually holds a
	// password.
	URL string `toml:"url" json:"url" env:"URL" required:"true" secret:"true" usage:"database connection URL"`
	// Password, when set, is the database password, so that URL need not
	// hold it. URL must then be a URL with a user, such as
	// postgres://user@host/db, and Open adds the password to it.
	Password string `toml:"password" json:"password" env:"PASSWORD" secret:"true" usage:"database password, added to the URL"`
	// MaxOpenConns caps the open connections. Zero means 20; negative,
	// no cap.
	MaxOpenConns int `toml:"max_open_conns" json:"max_open_conns" env:"MAX_OPEN_CONNS" default:"20" usage:"most open connections; negative for no cap"`
	// MaxIdleConns caps the idle connections kept for reuse. Zero means
	// 10, or MaxOpenConns when that is lower; negative keeps none.
	MaxIdleConns int `toml:"max_idle_conns" json:"max_idle_conns" env:"MAX_IDLE_CONNS" usage:"most idle connections kept; zero for 10 or max_open_conns if lower, negative for none"`
	// ConnMaxLifetime closes a connection this long after it opened.
	// Zero means 30 minutes; negative keeps it open.
	ConnMaxLifetime time.Duration `toml:"conn_max_lifetime" json:"conn_max_lifetime" env:"CONN_MAX_LIFETIME" default:"30m" usage:"how long a connection is reused; negative for no limit"`
	// ConnMaxIdleTime closes a connection idle this long. Zero or negative
	// keeps it.
	ConnMaxIdleTime time.Duration `toml:"conn_max_idle_time" json:"conn_max_idle_time" env:"CONN_MAX_IDLE_TIME" usage:"how long an idle connection is kept; zero for no limit"`
}

const (
	defaultMaxOpenConns    = 20
	defaultMaxIdleConns    = 10
	defaultConnMaxLifetime = 30 * time.Minute
)

// Validate reports more idle than open connections. An empty URL is left
// to the required tag, which github.com/luminyra/conf reports, and to Open.
func (cfg PoolConfig) Validate() error {
	return veto.Field("max_idle_conns", cfg.MaxIdleConns, func(n int) error {
		if open := cfg.withDefaults().MaxOpenConns; open > 0 && n > open {
			return veto.Fail("MORE_IDLE_THAN_OPEN", fmt.Sprintf("must not be more than max_open_conns (%d)", open))
		}
		return nil
	})
}

// withDefaults replaces zero values with their defaults.
func (cfg PoolConfig) withDefaults() PoolConfig {
	if cfg.MaxOpenConns == 0 {
		cfg.MaxOpenConns = defaultMaxOpenConns
	}
	if cfg.MaxIdleConns == 0 {
		cfg.MaxIdleConns = defaultMaxIdleConns
		if cfg.MaxOpenConns > 0 {
			cfg.MaxIdleConns = min(cfg.MaxIdleConns, cfg.MaxOpenConns)
		}
	}
	if cfg.ConnMaxLifetime == 0 {
		cfg.ConnMaxLifetime = defaultConnMaxLifetime
	}
	return cfg
}

// OpenPool validates cfg and opens only the *sql.DB, with the registered
// driver, such as "pgx" from github.com/jackc/pgx/v5/stdlib: for a replica
// in [Config.Replicas], or for a pool that [New] shares with other code. It
// adds Password to the URL, if set. Like [sql.Open], it does not connect:
// the first query does. Its errors never quote the URL or the password.
func (cfg PoolConfig) OpenPool(driver string) (*sql.DB, error) {
	if cfg.URL == "" {
		return nil, wrap("open", "", classify(ErrInvalid, errors.New("url is required")))
	}
	if err := cfg.Validate(); err != nil {
		return nil, wrap("open", "", classify(ErrInvalid, err))
	}
	dsn, err := cfg.dsn()
	if err != nil {
		return nil, wrap("open", "", classify(ErrInvalid, err))
	}
	if !slices.Contains(sql.Drivers(), driver) {
		return nil, wrap("open", "", classify(ErrInvalid, fmt.Errorf("driver %q is not registered (missing import?)", driver)))
	}
	pool, err := sql.Open(driver, dsn)
	if err != nil {
		// The driver's error can quote the URL, password and all.
		return nil, wrap("open", "", classify(ErrInvalid, fmt.Errorf("cannot open a %q pool", driver)))
	}
	// database/sql reads zero and negative values as no limit, and a
	// negative idle count as none.
	cfg = cfg.withDefaults()
	pool.SetMaxOpenConns(cfg.MaxOpenConns)
	pool.SetMaxIdleConns(cfg.MaxIdleConns)
	pool.SetConnMaxLifetime(cfg.ConnMaxLifetime)
	pool.SetConnMaxIdleTime(cfg.ConnMaxIdleTime)
	return pool, nil
}

// Open opens a pool for driver as [PoolConfig.OpenPool] does and returns a DB on it,
// configured by cfg. The DB owns the pool: Close closes it.
//
//	db, err := cask.Open("pgx", cfg.Database, cask.Config{Dialect: cask.Postgres})
func Open(driver string, pool PoolConfig, cfg Config) (*DB, error) {
	p, err := pool.OpenPool(driver)
	if err != nil {
		return nil, err
	}
	db, err := New(p, cfg)
	if err != nil {
		_ = p.Close()
		return nil, err
	}
	db.owned = true
	return db, nil
}

// dsn returns URL with Password, if set.
func (cfg PoolConfig) dsn() (string, error) {
	if cfg.Password == "" {
		return cfg.URL, nil
	}
	u, err := url.Parse(cfg.URL)
	if err != nil || u.Scheme == "" || u.User == nil {
		// The parse error would quote the URL.
		return "", errors.New("password needs url to be a URL with a user, such as postgres://user@host/db")
	}
	u.User = url.UserPassword(u.User.Username(), cfg.Password)
	return u.String(), nil
}
