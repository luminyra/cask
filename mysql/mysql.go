// Package mysql supplies the cask dialect for go-sql-driver/mysql.
package mysql

import (
	"errors"

	"github.com/go-sql-driver/mysql"
	"github.com/luminyra/cask"
)

// Dialect is cask's MySQL dialect with errors classified from MySQLError.
var Dialect = cask.MySQL(Classify)

// Classify maps error 1062 to Conflict and 1213 to Retryable.
func Classify(err error) cask.Class {
	if e, ok := errors.AsType[*mysql.MySQLError](err); ok && e != nil {
		switch e.Number {
		case 1062:
			return cask.Conflict
		case 1213:
			return cask.Retryable
		}
	}
	return cask.Other
}
