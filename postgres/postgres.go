// Package postgres registers pgx's database/sql driver under the name in
// [Driver], with one difference: it does not use a pooled connection that the
// server has closed. Open pools with it as with "pgx":
//
//	db, err := cask.Open(postgres.Driver, cfg.Database, cask.Config{Dialect: cask.Postgres})
//
// Its connections are pgx's, so conn.Raw gives a *stdlib.Conn. It is a module
// of its own so that cask does not depend on a driver.
package postgres

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

// Driver is the name of the driver, for cask.Open, cask.PoolConfig.OpenPool and
// [sql.Open].
const Driver = "cask-pgx"

func init() { sql.Register(Driver, checked{}) }

type checked struct{}

func (d checked) Open(dsn string) (driver.Conn, error) {
	c, err := d.OpenConnector(dsn)
	if err != nil {
		return nil, err
	}
	return c.Connect(context.Background())
}

func (checked) OpenConnector(dsn string) (driver.Connector, error) {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	return connector{stdlib.GetConnector(*cfg, stdlib.OptionShouldPing(shouldPing))}, nil
}

type connector struct{ driver.Connector }

func (connector) Driver() driver.Driver { return checked{} }

// shouldPing has pgx ping a pooled connection before its next use, and
// database/sql take another if that fails. pgx alone pings after a second
// without use, and trusts a connection until then: after a restart of the
// server, the next statement on each fails, and cannot be repeated, since the
// server may have run it. A server that ends a session closes the connection,
// though, and mostly says why, so a look at the socket tells.
func shouldPing(_ context.Context, p stdlib.ShouldPingParams) bool {
	return p.IdleDuration > time.Second || readable(p.Conn.PgConn().Conn())
}
