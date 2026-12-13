package cask

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/luminyra/resil"
)

// DB runs queries and transactions on a pool. It is safe for concurrent use.
type DB struct {
	pool     *sql.DB
	dialect  Dialect
	replicas []*sql.DB
	next     atomic.Uint64
	retry    resil.Retry
	hook     Hook
	now      func() time.Time
	tables   sync.Map
	owned    bool // Open opened the pool, and Close closes it.

	strictMigrations bool
}

// Config configures a DB.
type Config struct {
	// Dialect is required.
	Dialect Dialect
	// Replicas are optional read-only pools for reads made with OnReplica.
	Replicas []*sql.DB
	// Retry retries a whole transaction after serialization failure or deadlock.
	// Its Retryable field is ignored. The zero value makes three attempts.
	Retry resil.Retry
	// Hook observes every statement when set.
	Hook Hook
	// Now returns the time written to created and updated columns. Nil uses time.Now.
	Now func() time.Time
	// StrictMigrations makes Migrate fail with ErrChecksum when the database
	// has applied a migration newer than every migration file, as a newer
	// release does. By default Migrate accepts that, so an older release can
	// restart or be rolled back to, and logs a warning.
	StrictMigrations bool
}

// New returns a DB on pool. The caller keeps ownership of all pools.
func New(pool *sql.DB, cfg Config) (*DB, error) {
	if pool == nil || cfg.Dialect.engine == 0 {
		return nil, wrap("new", "", classify(ErrInvalid, errors.New("primary pool and dialect are required")))
	}
	if err := cfg.Retry.Validate(); err != nil {
		return nil, wrap("new", "", classify(ErrInvalid, err))
	}
	for i, replica := range cfg.Replicas {
		if replica == nil {
			return nil, wrap("new", "", classify(ErrInvalid, fmt.Errorf("replica %d is nil", i)))
		}
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return &DB{pool: pool, dialect: cfg.Dialect, replicas: slices.Clone(cfg.Replicas), retry: cfg.Retry, hook: cfg.Hook, now: now, strictMigrations: cfg.StrictMigrations}, nil
}

// Close closes the pool when [Open] opened it. On a DB from [New], whose
// pools the caller owns, it does nothing.
func (db *DB) Close() error {
	if !db.owned {
		return nil
	}
	return db.pool.Close()
}

// Pool returns the primary pool.
func (db *DB) Pool() *sql.DB { return db.pool }

// Dialect returns the configured dialect.
func (db *DB) Dialect() Dialect { return db.dialect }

// Ping checks the primary and every replica. Pass it to srv's App.Check.
func (db *DB) Ping(ctx context.Context) error {
	err := db.pool.PingContext(ctx)
	for _, replica := range db.replicas {
		err = errors.Join(err, replica.PingContext(ctx))
	}
	return wrap("ping", "", err)
}

type replicaKey struct{ db *DB }

// OnReplica returns a context in which this DB reads from a replica.
// Writes in that context fail with ErrReadOnly. A transaction in ctx wins.
// Without replicas, reads use the primary.
func (db *DB) OnReplica(ctx context.Context) context.Context {
	return context.WithValue(ctx, replicaKey{db}, true)
}

func (db *DB) onReplica(ctx context.Context) bool {
	return ctx.Value(replicaKey{db}) == true
}

// Querier is the method set shared by *sql.DB and *sql.Tx.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	PrepareContext(ctx context.Context, query string) (*sql.Stmt, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func (db *DB) connection(ctx context.Context, write bool) (Querier, error) {
	if tx := db.TxOf(ctx); tx != nil {
		return tx, nil
	}
	if db.onReplica(ctx) {
		if write {
			return nil, ErrReadOnly
		}
		if len(db.replicas) != 0 {
			i := (db.next.Add(1) - 1) % uint64(len(db.replicas))
			return db.replicas[i], nil
		}
	}
	return db.pool, nil
}

func (db *DB) observe(ctx context.Context, s Statement) (context.Context, func(error)) {
	if db.hook == nil {
		return ctx, nil
	}
	s.System = db.dialect.Name()
	return db.hook(ctx, s)
}

func (db *DB) driverError(op, table string, err error) error {
	if err == nil {
		return nil
	}
	if db.dialect.classifyError(err) == Conflict {
		err = classify(ErrConflict, err)
	}
	return wrap(op, table, err)
}
