package cask

import (
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func TestPoolConfigOpenPool(t *testing.T) {
	cfg := PoolConfig{URL: ":memory:", MaxOpenConns: 4, MaxIdleConns: 2, ConnMaxLifetime: time.Minute, ConnMaxIdleTime: time.Second}
	pool, err := cfg.OpenPool("sqlite")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if got := pool.Stats().MaxOpenConnections; got != 4 {
		t.Fatalf("max open = %d", got)
	}
	if err := pool.PingContext(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestOpen(t *testing.T) {
	db, err := Open("sqlite", PoolConfig{URL: ":memory:", MaxOpenConns: 1}, Config{Dialect: SQLite})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Ping(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := db.Pool().PingContext(t.Context()); err == nil {
		t.Fatal("Close left the pool open")
	}
	if _, err := Open("sqlite", PoolConfig{}, Config{Dialect: SQLite}); !errors.Is(err, ErrInvalid) {
		t.Errorf("no URL: %v", err)
	}
	if _, err := Open("sqlite", PoolConfig{URL: ":memory:"}, Config{}); !errors.Is(err, ErrInvalid) {
		t.Errorf("no dialect: %v", err)
	}
}

func TestCloseLeavesACallersPool(t *testing.T) {
	pool, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	db, err := New(pool, Config{Dialect: SQLite})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := pool.PingContext(t.Context()); err != nil {
		t.Fatalf("Close closed the caller's pool: %v", err)
	}
}

func TestPoolConfigOpenPoolHidesTheURL(t *testing.T) {
	_, err := PoolConfig{URL: "postgres://ann:hunter2@db/app"}.OpenPool("no-such-driver")
	if !errors.Is(err, ErrInvalid) || strings.Contains(err.Error(), "hunter2") || !strings.Contains(err.Error(), `"no-such-driver"`) {
		t.Fatalf("err = %v", err)
	}
	// A driver that was never imported says so, and an error without a
	// table names only the operation.
	if want := `cask: open: invalid input: driver "no-such-driver" is not registered (missing import?)`; err.Error() != want {
		t.Fatalf("err = %v, want %s", err, want)
	}
}

func TestPoolConfigValidate(t *testing.T) {
	for _, ok := range []PoolConfig{
		{MaxOpenConns: 2, MaxIdleConns: 2},
		{MaxIdleConns: 5},                    // the default 20 open
		{MaxOpenConns: -1, MaxIdleConns: 50}, // no cap
		{MaxOpenConns: 4},                    // idle defaults to 4, not 10
	} {
		if err := ok.Validate(); err != nil {
			t.Errorf("%+v: %v", ok, err)
		}
	}
	for cfg, want := range map[PoolConfig]string{
		{MaxOpenConns: 2, MaxIdleConns: 3}: "max_idle_conns must not be more than max_open_conns (2)",
		{MaxIdleConns: 21}:                 "max_idle_conns must not be more than max_open_conns (20)",
	} {
		if err := cfg.Validate(); err == nil || err.Error() != want {
			t.Errorf("%+v: err = %v, want %q", cfg, err, want)
		}
	}
	if _, err := (PoolConfig{}).OpenPool("sqlite"); !errors.Is(err, ErrInvalid) {
		t.Errorf("OpenPool without a URL: %v", err)
	}
}

// A zero value means the default its tag gives, and a negative one no limit.
func TestPoolConfigDefaults(t *testing.T) {
	for cfg, want := range map[PoolConfig]PoolConfig{
		{}:                 {MaxOpenConns: 20, MaxIdleConns: 10, ConnMaxLifetime: 30 * time.Minute},
		{MaxOpenConns: 4}:  {MaxOpenConns: 4, MaxIdleConns: 4, ConnMaxLifetime: 30 * time.Minute},
		{MaxOpenConns: -1}: {MaxOpenConns: -1, MaxIdleConns: 10, ConnMaxLifetime: 30 * time.Minute},
		{MaxIdleConns: -1, ConnMaxLifetime: -1, ConnMaxIdleTime: time.Second}: {MaxOpenConns: 20, MaxIdleConns: -1, ConnMaxLifetime: -1, ConnMaxIdleTime: time.Second},
	} {
		if got := cfg.withDefaults(); got != want {
			t.Errorf("%+v: got %+v, want %+v", cfg, got, want)
		}
	}
	pool, err := PoolConfig{URL: ":memory:"}.OpenPool("sqlite")
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if got := pool.Stats().MaxOpenConnections; got != 20 {
		t.Fatalf("max open = %d, want the default 20", got)
	}
}

// dsnDriver records the data source name that sql.Open passes it.
type dsnDriver struct{ dsn *string }

func (d dsnDriver) Open(string) (driver.Conn, error) { return nil, errors.ErrUnsupported }

func (d dsnDriver) OpenConnector(dsn string) (driver.Connector, error) {
	*d.dsn = dsn
	return nil, errors.ErrUnsupported
}

var openedDSN string

func init() { sql.Register("cask-dsn", dsnDriver{&openedDSN}) }

func TestPoolConfigPassword(t *testing.T) {
	cfg := PoolConfig{URL: "postgres://ann@db:5432/app?sslmode=disable", Password: "p@ss word"}
	cfg.OpenPool("cask-dsn")
	if openedDSN != "postgres://ann:p%40ss%20word@db:5432/app?sslmode=disable" {
		t.Fatalf("dsn = %q", openedDSN)
	}
	for name, bad := range map[string]PoolConfig{
		"no user":   {URL: "postgres://db/app", Password: "hunter2"},
		"not a URL": {URL: "ann:x@tcp(db)/app", Password: "hunter2"},
	} {
		_, err := bad.OpenPool("cask-dsn")
		if !errors.Is(err, ErrInvalid) || strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), "ann:x") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
