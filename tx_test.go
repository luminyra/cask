package cask

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/luminyra/resil"
)

func mustExec(t testing.TB, db *DB, ctx context.Context, sql string, args ...any) {
	t.Helper()
	if _, err := db.Exec(ctx, sql, args...); err != nil {
		t.Fatal(err)
	}
}

func TestTransactions(t *testing.T) {
	ctx := t.Context()
	var ops []string
	db := sqliteDB(t, Config{Hook: func(ctx context.Context, s Statement) (context.Context, func(error)) {
		ops = append(ops, s.Op)
		return ctx, func(error) {}
	}})
	mustExec(t, db, ctx, "CREATE TABLE numbers (n INTEGER)")
	another := sqliteDB(t, Config{})
	var callbacks []int
	db.AfterCommit(ctx, func(context.Context) { callbacks = append(callbacks, 0) })
	if db.TxOf(ctx) != nil || db.Conn(ctx) != db.Pool() {
		t.Fatal("incorrect out-of-transaction connection")
	}
	err := db.Tx(ctx, func(in context.Context) error {
		if db.TxOf(in) == nil || db.Conn(in) != db.TxOf(in) || another.TxOf(in) != nil {
			t.Fatal("transaction leaked into other DB")
		}
		if err := another.Tx(in, func(both context.Context) error {
			if db.TxOf(both) != db.TxOf(in) || another.TxOf(both) == nil {
				t.Fatal("transaction contexts did not compose")
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := db.TxWith(in, sql.TxOptions{ReadOnly: true}, func(context.Context) error { return nil }); !errors.Is(err, ErrInvalid) {
			t.Fatal(err)
		}
		mustExec(t, db, in, "INSERT INTO numbers VALUES (1)")
		db.AfterCommit(in, func(out context.Context) {
			if db.TxOf(out) != nil || out != ctx {
				t.Error("callback inherited completed transaction")
			}
			callbacks = append(callbacks, 1)
		})
		return db.Tx(in, func(nested context.Context) error {
			if db.TxOf(nested) != db.TxOf(in) {
				t.Fatal("nested transaction uses another connection")
			}
			db.AfterCommit(nested, func(context.Context) { panic("bad callback") })
			db.AfterCommit(nested, func(context.Context) { callbacks = append(callbacks, 2) })
			return nil
		})
	})
	if !errors.Is(err, ErrAfterCommit) || !reflect.DeepEqual(callbacks, []int{0, 1, 2}) {
		t.Fatal(callbacks, err)
	}
	abort := errors.New("abort")
	if err := db.Tx(ctx, func(in context.Context) error {
		mustExec(t, db, in, "INSERT INTO numbers VALUES (2)")
		db.AfterCommit(in, func(context.Context) { t.Error("callback from rolled back transaction") })
		return abort
	}); !errors.Is(err, abort) {
		t.Fatal(err)
	}
	func() {
		defer func() {
			if recover() != "panic in tx" {
				t.Error("transaction did not propagate panic")
			}
		}()
		_ = db.Tx(ctx, func(in context.Context) error {
			mustExec(t, db, in, "INSERT INTO numbers VALUES (3)")
			panic("panic in tx")
		})
	}()
	if got, err := db.List[int](ctx, "SELECT n FROM numbers"); err != nil || !reflect.DeepEqual(got, []int{1}) {
		t.Fatal(got, err)
	}
	if !reflect.DeepEqual(ops, []string{"exec", "begin", "exec", "commit", "begin", "exec", "rollback", "begin", "exec", "rollback", "query"}) {
		t.Fatal(ops)
	}
	if err := db.Tx(ctx, nil); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(ctx)
	defer cancel()
	if err := db.Tx(canceled, func(in context.Context) error { cancel(); return nil }); !errors.Is(err, context.Canceled) || strings.Count(err.Error(), "cask: commit") != 1 {
		t.Fatal(err)
	}
	if err := db.Tx(canceled, func(context.Context) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestReplicaReads(t *testing.T) {
	first, second := sqliteDB(t, Config{}), sqliteDB(t, Config{})
	db := sqliteDB(t, Config{Replicas: []*sql.DB{first.Pool(), second.Pool()}})
	ctx := t.Context()
	for i, d := range []*DB{db, first, second} {
		mustExec(t, d, ctx, "CREATE TABLE source (n INTEGER)")
		mustExec(t, d, ctx, "INSERT INTO source VALUES (@value)", Args{"value": i})
	}
	read := func(ctx context.Context, want int) {
		t.Helper()
		if got, err := db.Get[int](ctx, "SELECT n FROM source"); err != nil || got != want {
			t.Fatalf("source = %d, %v; want %d", got, err, want)
		}
	}
	onReplica := db.OnReplica(ctx)
	for _, want := range []int{1, 2, 1} {
		read(onReplica, want)
	}
	read(ctx, 0)
	if _, err := db.Exec(onReplica, "DELETE FROM source"); !errors.Is(err, ErrReadOnly) {
		t.Fatal(err)
	}
	if err := db.Tx(onReplica, func(context.Context) error { return nil }); !errors.Is(err, ErrReadOnly) {
		t.Fatal(err)
	}
	if err := db.Tx(ctx, func(in context.Context) error {
		read(db.OnReplica(in), 0)
		mustExec(t, db, db.OnReplica(in), "UPDATE source SET n = 7")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	read(ctx, 7)
	if got, err := first.Get[int](first.OnReplica(ctx), "SELECT n FROM source"); got != 1 || err != nil {
		t.Fatal(got, err)
	}
}

type retryConnector struct{ commits atomic.Int32 }

func (c *retryConnector) Driver() driver.Driver                        { return nil }
func (c *retryConnector) Connect(context.Context) (driver.Conn, error) { return retryConn{c}, nil }

type retryConn struct{ c *retryConnector }

func (retryConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unexpected Prepare") }
func (retryConn) Close() error                        { return nil }
func (c retryConn) Begin() (driver.Tx, error)         { return c, nil }
func (c retryConn) Commit() error {
	if c.c.commits.Add(1) == 1 {
		return pgState("40001")
	}
	return nil
}
func (retryConn) Rollback() error { return nil }

func TestRetryCommit(t *testing.T) {
	c := new(retryConnector)
	pool := sql.OpenDB(c)
	t.Cleanup(func() { _ = pool.Close() })
	db, err := New(pool, Config{Dialect: Postgres, Retry: resil.Retry{
		Delay: time.Nanosecond, Retryable: func(error) bool { t.Error("user-supplied retry predicate called"); return false },
	}})
	if err != nil {
		t.Fatal(err)
	}
	var attempt int
	var callbacks []string
	err = db.Tx(t.Context(), func(ctx context.Context) error {
		attempt++
		var registered = fmt.Sprint(attempt)
		db.AfterCommit(ctx, func(context.Context) { callbacks = append(callbacks, registered) })
		return nil
	})
	if err != nil || attempt != 2 || !reflect.DeepEqual(callbacks, []string{"2"}) {
		t.Fatal(attempt, callbacks, err)
	}
}

func TestTransactionHookPanicReleasesConnection(t *testing.T) {
	for _, op := range []string{"begin", "commit", "rollback"} {
		t.Run(op, func(t *testing.T) {
			db := sqliteDB(t, Config{Hook: func(ctx context.Context, stmt Statement) (context.Context, func(error)) {
				if stmt.Op != op {
					return ctx, nil
				}
				if op == "begin" {
					return ctx, func(error) { panic("hook failure") }
				}
				panic("hook failure")
			}})
			func() {
				defer func() {
					if got := recover(); got != "hook failure" {
						t.Errorf("panic = %v, want hook failure", got)
					}
				}()
				_ = db.Tx(t.Context(), func(context.Context) error {
					if op == "rollback" {
						return errors.New("abort")
					}
					return nil
				})
			}()
			if got := db.Pool().Stats().InUse; got != 0 {
				t.Errorf("%d connections still in use", got)
			}
		})
	}
}
