package cask

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

func TestHookContextCancelsQuery(t *testing.T) {
	var completed error
	db := sqliteDB(t, Config{Hook: func(ctx context.Context, _ Statement) (context.Context, func(error)) {
		child, cancel := context.WithCancel(ctx)
		cancel()
		return child, func(err error) { completed = err }
	}})
	if _, err := db.Get[int](t.Context(), "SELECT 1"); !errors.Is(err, context.Canceled) || !errors.Is(completed, context.Canceled) {
		t.Fatalf("query = %v, hook = %v; want context.Canceled", err, completed)
	}
}

func TestHookOperations(t *testing.T) {
	type hookKey struct{}
	const input = "value kept out of the statement"
	var hooks []Statement
	var completed int
	cfg := Config{Hook: func(ctx context.Context, stmt Statement) (context.Context, func(error)) {
		hooks = append(hooks, stmt)
		return context.WithValue(ctx, hookKey{}, stmt.Op), func(error) { completed++ }
	}}
	db := sqliteDB(t, cfg)
	ctx := t.Context()
	mustExec(t, db, ctx, "CREATE TABLE products (id INTEGER PRIMARY KEY, name TEXT, rank INTEGER, category TEXT, version INTEGER)")
	items := db.Table[product]("products")
	row := product{ID: 1, Name: input}
	filter := struct{ ID int }{1}

	call := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	call(items.Insert(ctx, &row))
	call(items.InsertAll(ctx, []product{{ID: 2, Name: input}}))
	call(items.Upsert(ctx, &row))
	_, err := items.Get(ctx, 1)
	call(err)
	call(items.Update(ctx, &row))
	_, err = items.Find(ctx, filter)
	call(err)
	_, err = items.Count(ctx, filter)
	call(err)
	_, err = items.Exists(ctx, filter)
	call(err)
	_, err = items.Page(ctx, filter)
	call(err)
	_, err = items.UpdateWhere(ctx, filter, Args{"name": input})
	call(err)
	_, err = items.DeleteWhere(ctx, filter)
	call(err)
	call(items.Delete(ctx, 2))
	_, err = db.Get[int](ctx, "SELECT COUNT(*) FROM products WHERE name = @name", Args{"name": input})
	call(err)
	abort := errors.New("stop")
	if err := db.Tx(ctx, func(context.Context) error { return abort }); !errors.Is(err, abort) {
		t.Fatal(err)
	}
	call(db.Migrate(ctx, fstest.MapFS{"1_add.sql": {Data: []byte("CREATE TABLE audit (id INTEGER PRIMARY KEY);")}}))
	seen := make(map[string]bool)
	for _, stmt := range hooks {
		seen[stmt.Op] = true
		if stmt.System != "sqlite" || strings.Contains(stmt.SQL, input) {
			t.Errorf("unexpected hook statement: %+v", stmt)
		}
		if stmt.Op == "insert_all" && stmt.Rows != 1 {
			t.Errorf("batch statement: %+v", stmt)
		}
	}
	for op := range strings.FieldsSeq("query exec insert insert_all upsert get update delete find count exists page update_where delete_where begin commit rollback migrate lock") {
		if !seen[op] {
			t.Errorf("missing hook for %q", op)
		}
	}
	if completed != len(hooks) {
		t.Fatalf("finished %d of %d hooks", completed, len(hooks))
	}
}

// A hook that bounds each statement and releases its context when the
// statement finishes must not end the transaction that begin started.
func TestHookContextDoesNotOwnTransaction(t *testing.T) {
	db := sqliteDB(t, Config{Hook: func(ctx context.Context, _ Statement) (context.Context, func(error)) {
		ctx, cancel := context.WithTimeout(ctx, time.Minute)
		return ctx, func(error) { cancel() }
	}})
	ctx := t.Context()
	mustExec(t, db, ctx, "CREATE TABLE marks (id INTEGER PRIMARY KEY)")
	for i := range 3 {
		err := db.Tx(ctx, func(ctx context.Context) error {
			_, err := db.Exec(ctx, "INSERT INTO marks (id) VALUES (@id)", Args{"id": i + 1})
			return err
		})
		if err != nil {
			t.Fatalf("transaction %d: %v", i, err)
		}
	}
	if n, err := db.Get[int](ctx, "SELECT COUNT(*) FROM marks"); n != 3 || err != nil {
		t.Fatal(n, err)
	}
}
