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

const (
	// lostRetries is how often a call takes another connection after its first
	// was lost, and reconnectWithin how long after the first loss it still does.
	lostRetries     = 2
	reconnectWithin = 5 * time.Second
)

// onPool runs do, and does so again on another connection when lost says that
// its own was lost before anything was done. It repeats a few times only: many
// callers do so at once, at a server that may be in trouble.
func onPool(lost func(error) bool, do func() error) error {
	err := do()
	deadline := time.Now().Add(reconnectWithin)
	for range lostRetries {
		if err == nil || !lost(err) || time.Now().After(deadline) {
			break
		}
		err = do()
	}
	return err
}

// beginOnPool begins a transaction on the pool, and does so again when the
// connection is lost. That is safe for a BEGIN alone: nothing of the
// transaction has run, and what the server may have begun ended with the
// connection. No later statement is ever run again on this account.
//
// It is for a connection that is lost during the BEGIN. Drivers tell
// database/sql of one that was lost in the pool, so that it takes another,
// if they notice before they send. That of cask/postgres does. pgx alone
// checks only those that were idle for more than a second, and leaves more
// lost connections after a restart than are tried here.
func (db *DB) beginOnPool(ctx context.Context, opts *sql.TxOptions) (tx *sql.Tx, err error) {
	err = onPool(lostConnection, func() (err error) {
		tx, err = db.pool.BeginTx(ctx, opts)
		return err
	})
	return tx, err
}

// neverSent reports whether err says that a statement did not reach the
// server. database/sql gives up with ErrBadConn when others keep handing it
// their lost connections, as in a full pool, and drivers return that only for
// what they did not send.
func neverSent(err error) bool { return errors.Is(err, driver.ErrBadConn) }

// lostConnection reports whether err, of a BEGIN, says that its connection is
// gone: the server ended the session, or reading or writing failed.
func lostConnection(err error) bool {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	// There was none yet. The driver of cask/postgres says so; of others, such
	// an error can look like a loss.
	if failed, ok := errors.AsType[interface {
		error
		ConnectFailed() bool
	}](err); ok && failed.ConnectFailed() {
		return false
	}
	if state, ok := errors.AsType[interface {
		error
		SQLState() string
	}](err); ok {
		switch code := state.SQLState(); code {
		case "57P01", "57P02", "57P05": // shutdown, crash, idle_session_timeout
			return true
		case "08P01": // PgBouncer had no connection for too long; the queue is long enough
			return false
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
	return neverSent(err) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}
