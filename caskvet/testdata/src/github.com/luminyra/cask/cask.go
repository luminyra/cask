// Package cask is a minimal stand-in for the analyzer tests.
package cask

import (
	"context"
	"database/sql"
)

type DB struct{}

func (db *DB) Tx(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) }

func (db *DB) TxWith(ctx context.Context, opts sql.TxOptions, fn func(context.Context) error) error {
	return fn(ctx)
}

func (db *DB) AfterCommit(ctx context.Context, fn func(context.Context)) {}

func (db *DB) Get[T any](ctx context.Context, query string, args ...any) (T, error) {
	var zero T
	return zero, nil
}

type Table[T any] struct{}

func (t *Table[T]) Insert(ctx context.Context, row *T) error { return nil }
