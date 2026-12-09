package app

import (
	"context"
	"database/sql"
	"log/slog"
	"time"

	"github.com/luminyra/cask"
)

type user struct{ Name string }

var global = context.Background()

func save(ctx context.Context, u *user) error { return nil }

func transactions(ctx context.Context, db *cask.DB, users *cask.Table[user]) error {
	u := &user{}
	_ = db.Tx(ctx, func(txCtx context.Context) error {
		if err := users.Insert(ctx, u); err != nil { // want `ctx is declared outside the transaction callback`
			return err
		}
		if err := save(ctx, u); err != nil { // want `ctx is declared outside`
			return err
		}
		if _, err := db.Get[int](global, "SELECT 1"); err != nil { // want `global is declared outside`
			return err
		}
		if err := save(context.Background(), u); err != nil { // want `context.Background inside a transaction callback`
			return err
		}
		timeout, cancel := context.WithTimeout(ctx, time.Second) // want `ctx is declared outside`
		defer cancel()
		_ = save(timeout, u)
		slog.InfoContext(ctx, "logged outside") // caskvet:ignore
		go func() {
			_ = save(ctx, u) // want `ctx is declared outside`
		}()
		db.AfterCommit(txCtx, func(context.Context) {
			_ = save(ctx, u)
		})
		db.AfterCommit(ctx, func(context.Context) {}) // want `ctx is declared outside`
		return users.Insert(txCtx, u)
	})

	// Shadowing the outer context is the recommended form.
	_ = db.Tx(ctx, func(ctx context.Context) error {
		inner, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		if err := save(inner, u); err != nil {
			return err
		}
		// A nested transaction joins the outer one, so its context is fine.
		return db.TxWith(ctx, sql.TxOptions{}, func(nested context.Context) error {
			if err := save(ctx, u); err != nil {
				return err
			}
			return save(nested, u)
		})
	})

	// An unnamed callback context leaves only outer contexts to use.
	_ = db.Tx(ctx, (func(context.Context) error {
		return save(ctx, u) // want `ctx is declared outside`
	}))

	// A callback that is not a literal is not inspected.
	_ = db.Tx(ctx, func(ctx context.Context) error { return nil })
	fn := func(context.Context) error { return save(ctx, u) }
	_ = db.Tx(ctx, fn)
	_ = context.TODO()
	return save(ctx, u)
}

type other struct{}

func (other) Tx(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) }

func notCask(ctx context.Context) error {
	return other{}.Tx(ctx, func(context.Context) error { return save(ctx, nil) })
}
