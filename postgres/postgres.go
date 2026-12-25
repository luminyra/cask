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
	"errors"
	"fmt"
	"io/fs"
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
	// For its error; see Connect.
	if _, err := parse(dsn); err != nil {
		return nil, err
	}
	return connector(dsn), nil
}

type connector string

// Connect parses the DSN anew, as pgx's driver does, for that reads the files
// it names too. A password or certificate may have changed since.
func (c connector) Connect(ctx context.Context) (driver.Conn, error) {
	cfg, err := parse(string(c))
	if err != nil {
		return nil, err
	}
	conn, err := stdlib.GetConnector(*cfg, stdlib.OptionShouldPing(shouldPing)).Connect(ctx)
	if err != nil {
		return nil, connectError{err}
	}
	return conn, nil
}

func (connector) Driver() driver.Driver { return checked{} }

// parse is pgx.ParseConfig with errors that hold nothing of the DSN. Those of
// pgx quote it, and mask a password only where they find one, which is not in
// "password = secret".
func parse(dsn string) (*pgx.ConnConfig, error) {
	cfg, err := pgx.ParseConfig(dsn)
	if err == nil {
		return cfg, nil
	}
	// A file may go missing long after Open. Its path is of the DSN too.
	if file, ok := errors.AsType[*fs.PathError](err); ok {
		return nil, fmt.Errorf("postgres: cannot %s a file that the connection string names: %w", file.Op, file.Err)
	}
	return nil, errors.New("postgres: the connection string is invalid; it is not quoted here, for it may hold a password")
}

// connectError tells cask that no connection was made, so that it does not
// take the error for the loss of a pooled one, and try again at once.
type connectError struct{ error }

func (e connectError) Unwrap() error     { return e.error }
func (connectError) ConnectFailed() bool { return true }

// shouldPing has pgx ping a pooled connection before its next use, and
// database/sql take another if that fails. pgx alone pings after a second
// without use, and trusts a connection until then: after a restart of the
// server, the next statement on each fails, and cannot be repeated, since the
// server may have run it. A server that ends a session closes the connection,
// though, and mostly says why, so a look at the socket tells.
func shouldPing(_ context.Context, p stdlib.ShouldPingParams) bool {
	return p.IdleDuration > time.Second || readable(p.Conn.PgConn().Conn())
}
