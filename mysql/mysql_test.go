package mysql_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	driver "github.com/go-sql-driver/mysql"
	"github.com/luminyra/cask"
	"github.com/luminyra/cask/mysql"
)

func TestClassify(t *testing.T) {
	if mysql.Dialect.Name() != "mysql" {
		t.Fatal(mysql.Dialect)
	}
	for n, want := range map[uint16]cask.Class{1062: cask.Conflict, 1213: cask.Retryable, 1205: cask.Other, 1048: cask.Other} {
		err := fmt.Errorf("driver: %w", &driver.MySQLError{Number: n})
		if got := mysql.Classify(err); got != want {
			t.Errorf("%d: %v, want %v", n, got, want)
		}
	}
	for _, err := range []error{nil, errors.New("unknown"), (*driver.MySQLError)(nil)} {
		if got := mysql.Classify(err); got != cask.Other {
			t.Error(got)
		}
	}
}

func TestDSN(t *testing.T) {
	for _, password := range []string{"plain", "p@ss:word/with?&=#%;'\"\\ space", "@", ":", "/", "пароль", "trailing@"} {
		dsn, err := mysql.DSN(cask.PoolConfig{URL: "app@tcp(db:3306)/shop?parseTime=true&loc=Asia%2FShanghai", Password: password})
		if err != nil {
			t.Fatalf("%q: %v", password, err)
		}
		c, err := driver.ParseDSN(dsn)
		if err != nil || c.Passwd != password || c.User != "app" || c.Addr != "db:3306" || c.DBName != "shop" || !c.ParseTime || c.Loc.String() != "Asia/Shanghai" {
			t.Errorf("%q: %q parsed as %+v, %v", password, dsn, c, err)
		}
	}
	// A password in the URL is replaced, and no password leaves the URL alone.
	if dsn, err := mysql.DSN(cask.PoolConfig{URL: "app:old@tcp(db)/shop", Password: "new"}); err != nil || dsn != "app:new@tcp(db:3306)/shop" {
		t.Fatal(dsn, err)
	}
	if dsn, err := mysql.DSN(cask.PoolConfig{URL: "any text"}); err != nil || dsn != "any text" {
		t.Fatal(dsn, err)
	}
	for name, cfg := range map[string]cask.PoolConfig{
		"no URL":  {Password: "hunter2"},
		"no user": {URL: "tcp(db)/shop", Password: "hunter2"},
		"bad DSN": {URL: "ann:x@tcp(db)/shop?timeout=forever", Password: "hunter2"},
	} {
		if _, err := mysql.DSN(cfg); err == nil || strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), "ann:x") {
			t.Errorf("%s: %v", name, err)
		}
	}
}
