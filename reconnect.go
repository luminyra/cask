package cask

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"net"
	"time"
)

// reconnectWithin is how long after its first lost connection a BEGIN is still
// tried again.
const reconnectWithin = 5 * time.Second

// beginOnPool begins a transaction on the pool, and does so again when the
// connection turns out to be lost, as every pooled one is after a restart of
// the server. That is safe for a BEGIN alone: nothing of the transaction has
// run, and what the server may have begun ended with the connection. No later
// statement is ever run again on this account.
//
// Drivers tell database/sql of a lost connection, so that it takes another,
// only if they notice before they send. pgx checks a connection that was idle
// for more than a second, and trusts one that was used since. The driver of
// cask/postgres checks every one; what is left then is a connection that is
// lost during the BEGIN.
func (db *DB) beginOnPool(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error) {
	tx, err := db.pool.BeginTx(ctx, opts)
	if err == nil || !lostConnection(err) {
		return tx, err
	}
	// The pool drops each connection that fails so. Once those that it has
	// now are gone, it opens a new one; if that is lost too, give up.
	deadline := time.Now().Add(reconnectWithin)
	for range db.pool.Stats().OpenConnections + 1 {
		if ctx.Err() != nil || time.Now().After(deadline) {
			break
		}
		if tx, err = db.pool.BeginTx(ctx, opts); err == nil || !lostConnection(err) {
			break
		}
	}
	return tx, err
}

// lostConnection reports whether err, of a BEGIN, says that its connection is
// gone: the server ended the session, or reading or writing failed.
func lostConnection(err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if state, ok := errors.AsType[interface {
		error
		SQLState() string
	}](err); ok {
		switch code := state.SQLState(); code {
		case "57P01", "57P02", "57P05": // shutdown, crash, idle_session_timeout
			return true
		default:
			return len(code) == 5 && code[:2] == "08" // connection exceptions
		}
	}
	// pgx's own errors of a connection have this method, and the server's
	// answers do not. What it returns is whether the BEGIN was not even sent,
	// which makes no difference here.
	if _, ok := errors.AsType[interface {
		error
		SafeToRetry() bool
	}](err); ok {
		return true
	}
	if op, ok := errors.AsType[*net.OpError](err); ok {
		return op.Op == "read" || op.Op == "write"
	}
	// database/sql gives up with ErrBadConn when others keep handing it their
	// lost connections, as in a full pool.
	return errors.Is(err, driver.ErrBadConn) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}
