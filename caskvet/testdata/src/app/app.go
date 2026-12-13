package app

import (
	"context"
	"database/sql"
	"log/slog"
	"net/http"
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

type service struct {
	ctx   context.Context
	db    *cask.DB
	users *cask.Table[user]
}

func (s *service) Context() context.Context { return s.ctx }

func (s *service) withUser(ctx context.Context) context.Context { return ctx }

type holder struct{ ctx context.Context }

// Contexts reached through fields, package variables and methods.
func (s *service) handle(w http.ResponseWriter, r *http.Request) {
	u := &user{}
	_ = s.db.Tx(r.Context(), func(ctx context.Context) error {
		if err := s.users.Insert(r.Context(), u); err != nil { // want `r.Context\(\) returns a context from outside the transaction callback`
			return err
		}
		if err := save(s.ctx, u); err != nil { // want `s.ctx comes from outside the transaction callback`
			return err
		}
		if err := save((*s).ctx, u); err != nil { // want `\(\*s\).ctx comes from outside`
			return err
		}
		if err := save(s.Context(), u); err != nil { // want `s.Context\(\) returns a context from outside`
			return err
		}
		if err := save(contexts[0], u); err != nil { // want `contexts\[0\] comes from outside`
			return err
		}
		// Derived from the callback's context, or declared inside it.
		if err := save(s.withUser(ctx), u); err != nil {
			return err
		}
		if err := save(r.WithContext(ctx).Context(), u); err != nil {
			return err
		}
		h := holder{ctx: ctx}
		if err := save(h.ctx, u); err != nil {
			return err
		}
		local := []context.Context{ctx}
		if err := save(local[0], u); err != nil {
			return err
		}
		inner := r.WithContext(ctx)
		return save(inner.Context(), u)
	})
}

var contexts = []context.Context{context.Background()}
