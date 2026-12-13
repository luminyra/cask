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

func TestPoolConfigOpen(t *testing.T) {
	cfg := PoolConfig{URL: ":memory:", MaxOpenConns: 4, MaxIdleConns: 2, ConnMaxLifetime: time.Minute, ConnMaxIdleTime: time.Second}
	pool, err := cfg.Open("sqlite")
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

func TestPoolConfigOpenHidesTheURL(t *testing.T) {
	_, err := PoolConfig{URL: "postgres://ann:hunter2@db/app"}.Open("no-such-driver")
	if !errors.Is(err, ErrInvalid) || strings.Contains(err.Error(), "hunter2") || !strings.Contains(err.Error(), `"no-such-driver"`) {
		t.Fatalf("err = %v", err)
	}
}

func TestPoolConfigValidate(t *testing.T) {
	if err := (PoolConfig{URL: "x", MaxOpenConns: 2, MaxIdleConns: 2}).Validate(); err != nil {
		t.Fatal(err)
	}
	if err := (PoolConfig{URL: "x", MaxIdleConns: 5}).Validate(); err != nil {
		t.Fatalf("no cap on open connections: %v", err)
	}
	err := PoolConfig{MaxOpenConns: 2, MaxIdleConns: 3, ConnMaxLifetime: -1}.Validate()
	for _, want := range []string{"max_idle_conns must not be more than max_open_conns (2)", "conn_max_lifetime must be at least 0s"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("err = %v, want %q", err, want)
		}
	}
	if err := (PoolConfig{URL: "x", MaxOpenConns: -1}).Validate(); err == nil {
		t.Error("a negative size was accepted")
	}
	if _, err := (PoolConfig{}).Open("sqlite"); !errors.Is(err, ErrInvalid) {
		t.Errorf("Open without a URL: %v", err)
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
	cfg.Open("cask-dsn")
	if openedDSN != "postgres://ann:p%40ss%20word@db:5432/app?sslmode=disable" {
		t.Fatalf("dsn = %q", openedDSN)
	}
	for name, bad := range map[string]PoolConfig{
		"no user":   {URL: "postgres://db/app", Password: "hunter2"},
		"not a URL": {URL: "ann:x@tcp(db)/app", Password: "hunter2"},
	} {
		_, err := bad.Open("cask-dsn")
		if !errors.Is(err, ErrInvalid) || strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), "ann:x") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
