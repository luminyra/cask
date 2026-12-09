package mysql_test

import (
	"errors"
	"fmt"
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
