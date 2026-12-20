package cask

import (
	"context"
	"database/sql"
	"errors"
	"sync"

	"github.com/luminyra/errs"
)

type txKey struct{ db *DB }

type txState struct {
	tx   *sql.Tx
	opts sql.TxOptions

	mu        sync.Mutex
	callbacks []func(context.Context)
	closed    bool
}

func (db *DB) transaction(ctx context.Context) *txState {
	state, _ := ctx.Value(txKey{db}).(*txState)
	return state
}

// Tx runs fn in a transaction carried by its context. Nested calls on this
// DB join the outer transaction. Serialization failures and deadlocks can
// replay fn, so it must be safe to run again.
func (db *DB) Tx(ctx context.Context, fn func(context.Context) error) error {
	return db.TxWith(ctx, sql.TxOptions{}, fn)
}

// TxWith is Tx with options. Inside an existing transaction it fails with
// ErrInvalid unless opts is the zero value.
func (db *DB) TxWith(ctx context.Context, opts sql.TxOptions, fn func(context.Context) error) error {
	if fn == nil {
		return wrap("begin", "", classify(ErrInvalid, errors.New("nil transaction function")))
	}
	if db.transaction(ctx) != nil {
		if opts != (sql.TxOptions{}) {
			return wrap("begin", "", classify(ErrInvalid, errors.New("nested transaction options")))
		}
		return fn(ctx)
	}
	if db.onReplica(ctx) {
		return wrap("begin", "", ErrReadOnly)
	}

	retry := db.retry
	retry.Retryable = func(err error) bool { return db.dialect.Classify(err) == Retryable }
	var callbacks []func(context.Context)
	err := retry.Do(ctx, func(ctx context.Context) error {
		var err error
		callbacks, err = db.txAttempt(ctx, opts, fn)
		return err
	})
	if err != nil {
		return err
	}

	var caught []error
	for _, callback := range callbacks {
		if err := errs.Recover(func() { callback(ctx) }); err != nil {
			caught = append(caught, err)
		}
	}
	if len(caught) != 0 {
		return wrap("after_commit", "", classify(ErrAfterCommit, errors.Join(caught...)))
	}
	return nil
}

func (db *DB) txAttempt(ctx context.Context, opts sql.TxOptions, fn func(context.Context) error) ([]func(context.Context), error) {
	tx, err := db.begin(ctx, db.pool, &opts)
	if err != nil {
		return nil, err
	}
	state := &txState{tx: tx, opts: opts}
	txContext := context.WithValue(ctx, txKey{db}, state)
	finished := false
	defer func() {
		if !finished {
			state.takeCallbacks()
			db.rollback(txContext, tx)
		}
	}()
	if err = fn(txContext); err != nil {
		return nil, err
	}
	callbacks := state.takeCallbacks()
	err = db.end(txContext, "commit", func() error {
		finished = true
		err := tx.Commit()
		// database/sql rolls back a transaction whose context ends.
		if errors.Is(err, sql.ErrTxDone) && ctx.Err() != nil {
			err = errors.Join(ctx.Err(), err)
		}
		return err
	})
	return callbacks, err
}

type txBeginner interface {
	BeginTx(context.Context, *sql.TxOptions) (*sql.Tx, error)
}

func (db *DB) begin(ctx context.Context, conn txBeginner, opts *sql.TxOptions) (*sql.Tx, error) {
	// database/sql rolls the transaction back when the BeginTx context ends,
	// so it must be the caller's: a hook that bounds or cancels its own
	// context when the begin statement finishes would end every transaction.
	_, done := db.observe(ctx, Statement{Op: "begin"})
	tx, err := conn.BeginTx(ctx, opts)
	err = db.driverError("begin", "", err)
	if done != nil {
		delivered := false
		defer func() {
			// A hook may panic before the caller can take ownership.
			if !delivered && tx != nil {
				_ = tx.Rollback()
			}
		}()
		done(err)
		delivered = true
	}
	return tx, err
}

func (db *DB) rollback(ctx context.Context, tx *sql.Tx) {
	// If the hook panics before starting rollback, still release the connection.
	defer tx.Rollback()
	_ = db.end(ctx, "rollback", tx.Rollback)
}

func (db *DB) end(ctx context.Context, op string, finish func() error) (err error) {
	// database/sql does not take a context for Commit or Rollback.
	_, done := db.observe(ctx, Statement{Op: op})
	if done != nil {
		defer func() { done(err) }()
	}
	return db.driverError(op, "", finish())
}

// TxOf returns this DB's transaction in ctx, or nil.
func (db *DB) TxOf(ctx context.Context) *sql.Tx {
	if state := db.transaction(ctx); state != nil {
		return state.tx
	}
	return nil
}

// Conn returns this DB's transaction in ctx, or its primary pool. It matches
// sqlc's DBTX interface.
func (db *DB) Conn(ctx context.Context) Querier {
	if tx := db.TxOf(ctx); tx != nil {
		return tx
	}
	return db.pool
}

// AfterCommit runs fn after the outermost transaction in ctx commits, in
// registration order. Outside a transaction it runs immediately. Rollback
// and retry discard callbacks registered by that attempt.
func (db *DB) AfterCommit(ctx context.Context, fn func(context.Context)) {
	state := db.transaction(ctx)
	if state == nil {
		fn(ctx)
		return
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if !state.closed {
		state.callbacks = append(state.callbacks, fn)
	}
}

func (s *txState) takeCallbacks() []func(context.Context) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	callbacks := s.callbacks
	s.callbacks = nil
	return callbacks
}
