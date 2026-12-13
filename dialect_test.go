package cask

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"testing"

	"github.com/luminyra/errs"
)

type pgState string

func (e pgState) Error() string    { return string(e) }
func (e pgState) SQLState() string { return string(e) }

type sqliteCode int

func (e sqliteCode) Error() string { return fmt.Sprint(int(e)) }
func (e sqliteCode) Code() int     { return int(e) }

func TestDialects(t *testing.T) {
	for _, tc := range []struct {
		d                         Dialect
		name, placeholder, quoted string
		limit                     int
	}{
		{Postgres, "postgresql", "$23", `"one"."two"`, 65535},
		{MySQL(nil), "mysql", "?", "`one`.`two`", 65535},
		{SQLite, "sqlite", "?", `"one"."two"`, 32766},
	} {
		if tc.d.Name() != tc.name || tc.d.placeholder(23) != tc.placeholder || tc.d.qualified("one.two") != tc.quoted || tc.d.parameterLimit() != tc.limit {
			t.Errorf("invalid dialect %s", tc.name)
		}
	}
	for _, tc := range []struct {
		d     Dialect
		err   error
		class Class
	}{
		{Postgres, pgState("23505"), Conflict}, {Postgres, pgState("40001"), Retryable}, {Postgres, pgState("40P01"), Retryable},
		{Postgres, pgState("23503"), Other}, {Postgres, errors.New("other"), Other},
		{SQLite, sqliteCode(2067), Conflict}, {SQLite, sqliteCode(1555), Conflict},
		{SQLite, sqliteCode(517), Retryable}, {SQLite, sqliteCode(262), Retryable},
		{SQLite, sqliteCode(19), Other}, {SQLite, errors.New("other"), Other}, {MySQL(nil), errors.New("other"), Other},
	} {
		if got := tc.d.classifyError(fmt.Errorf("driver: %w", tc.err)); got != tc.class {
			t.Errorf("%v classified as %d, want %d", tc.err, got, tc.class)
		}
	}
}

func TestColumns(t *testing.T) {
	for name, want := range map[string]string{
		"ID": "id", "UserID": "user_id", "IDs": "ids", "UserIDs": "user_ids",
		"HTTPCode": "http_code", "URLPath": "url_path", "Address2": "address2",
		"V2Name": "v2_name", "CreatedAt": "created_at", "OAuth2Token": "o_auth2_token",
	} {
		if got := snakeCase(name); got != want {
			t.Errorf("%s -> %s, want %s", name, got, want)
		}
	}
	field := reflect.TypeFor[struct {
		UserID int `db:"user,pk"`
	}]().Field(0)
	if n, o := columnTag(field); n != "user" || len(o) != 1 || o[0] != "pk" {
		t.Fatalf("tag = %s %v", n, o)
	}
	if !identifier("_some2") || identifier("7a") || identifier("a-b") || identifier("") {
		t.Fatal("invalid identifier rules")
	}
}

func TestErrorCatalogue(t *testing.T) {
	ctx := t.Context()
	db := sqliteDB(t, Config{})
	table := productTable(t, db)
	if err := table.Insert(ctx, &product{ID: 1}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		kind   error
		code   string
		status int
		cause  error
	}{
		{ErrNotFound, "NOT_FOUND", 404, table.Delete(ctx, 2)},
		{ErrConflict, "CONFLICT", 409, table.Insert(ctx, &product{ID: 1})},
		{ErrStale, "STALE", 409, table.Update(ctx, &product{ID: 1})},
		{ErrTooManyRows, "TOO_MANY_ROWS", 500, resultError(db.Get[int](ctx, "SELECT 1 UNION ALL SELECT 2"))},
		{ErrBadOrder, "BAD_ORDER", 400, resultError(table.Find(ctx, nil, Order("missing", "id")))},
		{ErrBadCursor, "BAD_CURSOR", 400, resultError(table.Page(ctx, nil, After("%%%")))},
		{ErrEmptyFilter, "EMPTY_FILTER", 400, resultError(table.DeleteWhere(ctx, nil))},
		{ErrReadOnly, "READ_ONLY", 500, table.Delete(db.OnReplica(ctx), 1)},
		{ErrInvalid, "INVALID", 500, resultError(db.Exec(ctx, "SELECT @missing"))},
		{ErrAfterCommit, "AFTER_COMMIT", 500, db.Tx(ctx, func(txCtx context.Context) error {
			db.AfterCommit(txCtx, func(context.Context) { panic("callback panic") })
			return nil
		})},
		{ErrDirty, "DIRTY", 500, migrationCatalogueError(t, ErrDirty)},
		{ErrChecksum, "CHECKSUM", 500, migrationCatalogueError(t, ErrChecksum)},
		{ErrOutOfOrder, "OUT_OF_ORDER", 500, migrationCatalogueError(t, ErrOutOfOrder)},
	} {
		err := tc.cause
		status, ok := errors.AsType[interface {
			error
			HTTPStatus() int
		}](err)
		code, _ := errs.Code.From(err)
		if !ok || status.HTTPStatus() != tc.status || code != "CASK_"+tc.code || !errors.Is(err, tc.kind) {
			t.Errorf("%v: code %s, status %v", err, code, status)
		}
	}
	if wrap("get", "", nil) != nil || !errors.Is(wrap("get", "", classify(ErrInvalid, nil)), ErrInvalid) {
		t.Fatal("unexpected error wrapping")
	}
	if !ErrInvalid.(sentinel).Is(ErrInvalid) || ErrInvalid.(sentinel).Is(ErrConflict) {
		t.Fatal("sentinel identity")
	}
}

func resultError[T any](_ T, err error) error { return err }

func migrationCatalogueError(t *testing.T, kind error) error {
	t.Helper()
	db := sqliteDB(t, Config{})
	ctx := t.Context()
	if kind == ErrDirty {
		files := migrationFiles(map[string]string{"1_failed.sql": "-- cask:no-transaction\nINSERT INTO missing VALUES (1);"})
		if err := db.Migrate(ctx, files); err == nil {
			t.Fatal("expected first migration to fail")
		}
		return db.Migrate(ctx, files)
	}
	files := migrationFiles(map[string]string{"2_applied.sql": "CREATE TABLE markers (id INTEGER);"})
	if err := db.Migrate(ctx, files); err != nil {
		t.Fatal(err)
	}
	if kind == ErrChecksum {
		return db.Migrate(ctx, migrationFiles(map[string]string{"2_applied.sql": "CREATE TABLE markers (id INTEGER, note TEXT);"}))
	}
	maps.Copy(files, migrationFiles(map[string]string{"1_earlier.sql": "SELECT 1;"}))
	return db.Migrate(ctx, files)
}
