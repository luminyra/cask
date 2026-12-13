package cask

import (
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"time"

	"github.com/luminyra/veto"
)

// PoolConfig sizes a connection pool. Its tags let github.com/luminyra/conf
// and YAML decoders fill it; nest it in a service's configuration under
// env:"DATABASE" to read DATABASE_URL, DATABASE_MAX_OPEN_CONNS and so on.
// Zero sizes and durations keep the database/sql defaults.
type PoolConfig struct {
	// URL is the data source name the driver opens, such as
	// postgres://user:password@host/db. It is secret: it usually holds a
	// password.
	URL string `yaml:"url" json:"url" env:"URL" required:"true" secret:"true" usage:"database connection URL"`
	// Password, when set, is the database password, so that URL need not
	// hold it. URL must then be a URL with a user, such as
	// postgres://user@host/db, and Open adds the password to it.
	Password string `yaml:"password" json:"password" env:"PASSWORD" secret:"true" usage:"database password, added to the URL"`
	// MaxOpenConns caps the open connections; zero means no cap.
	MaxOpenConns int `yaml:"max_open_conns" json:"max_open_conns" env:"MAX_OPEN_CONNS" default:"20" usage:"most open connections"`
	// MaxIdleConns caps the idle connections kept for reuse.
	MaxIdleConns int `yaml:"max_idle_conns" json:"max_idle_conns" env:"MAX_IDLE_CONNS" default:"10" usage:"most idle connections kept"`
	// ConnMaxLifetime closes a connection this long after it opened;
	// zero keeps it.
	ConnMaxLifetime time.Duration `yaml:"conn_max_lifetime" json:"conn_max_lifetime" env:"CONN_MAX_LIFETIME" default:"30m" usage:"how long a connection is reused"`
	// ConnMaxIdleTime closes a connection idle this long; zero keeps it.
	ConnMaxIdleTime time.Duration `yaml:"conn_max_idle_time" json:"conn_max_idle_time" env:"CONN_MAX_IDLE_TIME" usage:"how long an idle connection is kept"`
}

// Validate reports every invalid setting: a negative size or duration, or
// more idle than open connections. An empty URL is left to the required
// tag, which github.com/luminyra/conf reports, and to Open.
func (cfg PoolConfig) Validate() error {
	return veto.All(
		veto.Field("max_open_conns", cfg.MaxOpenConns, veto.Min(0)),
		veto.Field("max_idle_conns", cfg.MaxIdleConns, veto.Min(0), func(n int) error {
			if cfg.MaxOpenConns > 0 && n > cfg.MaxOpenConns {
				return veto.Fail("MORE_IDLE_THAN_OPEN", fmt.Sprintf("must not be more than max_open_conns (%d)", cfg.MaxOpenConns))
			}
			return nil
		}),
		veto.Field("conn_max_lifetime", cfg.ConnMaxLifetime, veto.Min[time.Duration](0)),
		veto.Field("conn_max_idle_time", cfg.ConnMaxIdleTime, veto.Min[time.Duration](0)),
	)
}

// Open validates cfg and opens a pool with the registered driver, such as
// "pgx" from github.com/jackc/pgx/v5/stdlib. It adds Password to the URL,
// if set. Like [sql.Open], it does not connect: the first query does. Its
// errors never quote the URL or the password.
func (cfg PoolConfig) Open(driver string) (*sql.DB, error) {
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
	pool, err := sql.Open(driver, dsn)
	if err != nil {
		// The driver's error can quote the URL, password and all.
		return nil, wrap("open", "", classify(ErrInvalid, fmt.Errorf("cannot open a %q pool", driver)))
	}
	pool.SetMaxOpenConns(cfg.MaxOpenConns)
	pool.SetMaxIdleConns(cfg.MaxIdleConns)
	pool.SetConnMaxLifetime(cfg.ConnMaxLifetime)
	pool.SetConnMaxIdleTime(cfg.ConnMaxIdleTime)
	return pool, nil
}

// Open opens a pool for driver as pool.Open does and returns a DB on it,
// configured by cfg. The DB owns the pool: Close closes it.
//
//	db, err := cask.Open("pgx", cfg.Database, cask.Config{Dialect: cask.Postgres})
func Open(driver string, pool PoolConfig, cfg Config) (*DB, error) {
	p, err := pool.Open(driver)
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
