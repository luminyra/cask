package cask

import (
	"context"
	"database/sql"
	"fmt"
	"iter"
	"reflect"
	"slices"
)

// Get returns the only row. It reports ErrNotFound for no rows and
// ErrTooManyRows for more than one row.
func (db *DB) Get[T any](ctx context.Context, query string, args ...any) (T, error) {
	query, values, err := bindSQL(ctx, db.dialect, query, args)
	if err != nil {
		var zero T
		return zero, wrap("query", "", err)
	}
	return readOne[T](db, ctx, Statement{Op: "query", SQL: query}, values, false)
}

// List returns every row. No rows returns an empty, non-nil slice.
func (db *DB) List[T any](ctx context.Context, query string, args ...any) ([]T, error) {
	query, values, err := bindSQL(ctx, db.dialect, query, args)
	if err != nil {
		return nil, wrap("query", "", err)
	}
	return readList[T](db, ctx, Statement{Op: "query", SQL: query}, values)
}

// All streams rows. Breaking out of the loop closes the rows. Iteration
// stops after an error.
func (db *DB) All[T any](ctx context.Context, query string, args ...any) iter.Seq2[T, error] {
	return func(yield func(T, error) bool) {
		sql, values, err := bindSQL(ctx, db.dialect, query, args)
		if err != nil {
			var zero T
			yield(zero, wrap("query", "", err))
			return
		}
		streamRows(db, ctx, Statement{Op: "query", SQL: sql}, values, yield)
	}
}

// Exec runs a statement that returns no rows.
func (db *DB) Exec(ctx context.Context, query string, args ...any) (sql.Result, error) {
	sql, values, err := bindSQL(ctx, db.dialect, query, args)
	if err != nil {
		return nil, wrap("exec", "", err)
	}
	return db.exec(ctx, Statement{Op: "exec", SQL: sql}, values)
}

func (db *DB) exec(ctx context.Context, stmt Statement, args []any) (result sql.Result, err error) {
	args, err = db.parameters(args)
	if err != nil {
		return nil, wrap(stmt.Op, stmt.Table, err)
	}
	conn, err := db.connection(ctx, true)
	if err != nil {
		return nil, wrap(stmt.Op, stmt.Table, err)
	}
	ctx, finish := db.observe(ctx, stmt)
	if finish != nil {
		defer func() { finish(err) }()
	}
	err = send(conn, func() (err error) {
		result, err = conn.ExecContext(ctx, stmt.SQL, args...)
		return err
	})
	return result, db.driverError(stmt.Op, stmt.Table, err)
}

// send runs do, which sends a statement on conn, and does so again when that
// is a pool and the statement never left. In a transaction it cannot: that is
// gone with its connection.
func send(conn Querier, do func() error) error {
	if _, ok := conn.(*sql.Tx); ok {
		return do()
	}
	return onPool(neverSent, do)
}

// parameters returns args with each Time encoded for the dialect. It reports
// more bound values than the dialect accepts in one statement, as a long in
// list can bind, before the driver fails on them.
func (db *DB) parameters(args []any) ([]any, error) {
	if limit := db.dialect.parameterLimit(); len(args) > limit {
		return nil, classify(ErrInvalid, fmt.Errorf("%d bound values exceed the %s limit of %d", len(args), db.dialect.Name(), limit))
	}
	cloned := false
	for i, arg := range args {
		if t, ok := arg.(Time); ok {
			if !cloned { // args can be the caller's
				args, cloned = slices.Clone(args), true
			}
			args[i] = db.dialect.TimeArg(t.Time)
		}
	}
	return args, nil
}

// query runs the entire consumer under the statement hook, including closing
// the cursor on early exit.
func (db *DB) query(ctx context.Context, stmt Statement, args []any, write bool, consume func(*sql.Rows) error) (err error) {
	args, err = db.parameters(args)
	if err != nil {
		return wrap(stmt.Op, stmt.Table, err)
	}
	conn, err := db.connection(ctx, write)
	if err != nil {
		return wrap(stmt.Op, stmt.Table, err)
	}
	ctx, finish := db.observe(ctx, stmt)
	if finish != nil {
		defer func() { finish(err) }()
	}
	var rows *sql.Rows
	err = send(conn, func() (err error) {
		rows, err = conn.QueryContext(ctx, stmt.SQL, args...)
		return err
	})
	if err != nil {
		return db.driverError(stmt.Op, stmt.Table, err)
	}
	defer func() {
		if closeErr := rows.Close(); err == nil && closeErr != nil {
			err = db.driverError(stmt.Op, stmt.Table, closeErr)
		}
	}()
	return db.driverError(stmt.Op, stmt.Table, consume(rows))
}

func readOne[T any](db *DB, ctx context.Context, stmt Statement, args []any, write bool) (T, error) {
	var value T
	err := db.query(ctx, stmt, args, write, func(rows *sql.Rows) error {
		if !rows.Next() {
			if err := rows.Err(); err != nil {
				return err
			}
			return ErrNotFound
		}
		decoder, err := prepareDecoder(reflect.TypeFor[T](), rows, &value)
		if err != nil {
			return err
		}
		if err := decoder.scan(rows); err != nil {
			return classify(ErrInvalid, err)
		}
		if rows.Next() {
			return ErrTooManyRows
		}
		return rows.Err()
	})
	if err != nil {
		var zero T
		return zero, err
	}
	return value, nil
}

func readList[T any](db *DB, ctx context.Context, stmt Statement, args []any) ([]T, error) {
	result := make([]T, 0)
	err := readRows(db, ctx, stmt, args, func(value T) bool {
		result = append(result, value)
		return true
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func streamRows[T any](db *DB, ctx context.Context, stmt Statement, args []any, yield func(T, error) bool) {
	stopped := false
	err := readRows(db, ctx, stmt, args, func(value T) bool {
		stopped = !yield(value, nil)
		return !stopped
	})
	if err != nil && !stopped {
		var zero T
		yield(zero, err)
	}
}

func readRows[T any](db *DB, ctx context.Context, stmt Statement, args []any, yield func(T) bool) error {
	return db.query(ctx, stmt, args, false, func(rows *sql.Rows) error {
		var value, zero T
		decoder, err := prepareDecoder(reflect.TypeFor[T](), rows, &value)
		if err != nil {
			return err
		}
		for rows.Next() {
			value = zero
			if err := decoder.scan(rows); err != nil {
				return classify(ErrInvalid, err)
			}
			if !yield(value) {
				return nil
			}
		}
		return rows.Err()
	})
}
