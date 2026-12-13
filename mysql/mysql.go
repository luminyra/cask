// Package mysql supplies the cask dialect for go-sql-driver/mysql, and DSN
// for a cask.PoolConfig whose password is kept out of the URL.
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

// DSN returns the go-sql-driver data source name for cfg: cfg.URL, a DSN
// such as app@tcp(db:3306)/shop?parseTime=true, with cfg.Password as its
// password when set, so that the password can come from a secret of its own
// rather than be written into the URL. The driver's DSN syntax needs no
// escaping of the password. Its errors never quote the URL or the password.
//
// cask.PoolConfig.OpenPool adds a password only to a URL, so pass the result
// as URL with an empty Password:
//
//	dsn, err := mysql.DSN(cfg.Database)
//	if err != nil {
//		return err
//	}
//	cfg.Database.URL, cfg.Database.Password = dsn, ""
//	db, err := cask.Open("mysql", cfg.Database, cask.Config{Dialect: mysql.Dialect})
func DSN(cfg cask.PoolConfig) (string, error) {
	if cfg.URL == "" {
		return "", errors.New("mysql: url is required")
	}
	if cfg.Password == "" {
		return cfg.URL, nil
	}
	c, err := mysql.ParseDSN(cfg.URL)
	if err != nil {
		// The parse error can quote the URL.
		return "", errors.New("mysql: url is not a MySQL DSN, such as user@tcp(host:3306)/db")
	}
	if c.User == "" {
		return "", errors.New("mysql: password needs url to name a user, such as user@tcp(host:3306)/db")
	}
	c.Passwd = cfg.Password
	return c.FormatDSN(), nil
}
