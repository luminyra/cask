package cask

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"strings"
	"testing"
	"time"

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
		if got := tc.d.Classify(fmt.Errorf("driver: %w", tc.err)); got != tc.class {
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

func TestDialectIs(t *testing.T) {
	dialects := []Dialect{Postgres, MySQL(nil), SQLite}
	for i, d := range dialects {
		for j, other := range dialects {
			if d.Is(other) != (i == j) {
				t.Errorf("%s.Is(%s) = %t", d.Name(), other.Name(), d.Is(other))
			}
		}
		if d.Is(Dialect{}) || (Dialect{}).Is(d) {
			t.Errorf("%s matches the zero dialect", d.Name())
		}
	}
	if !MySQL(func(error) Class { return Conflict }).Is(MySQL(nil)) {
		t.Error("MySQL dialects differ by classifier")
	}
	if (Dialect{}).Is(Dialect{}) {
		t.Error("zero dialect is a database")
	}
}

func TestRebind(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"none", "SELECT 1", "SELECT 1"},
		{"empty", "", ""},
		{"order", "UPDATE t SET a = ?, b = ? WHERE id = ?", "UPDATE t SET a = $1, b = $2 WHERE id = $3"},
		{"edges", "?=?", "$1=$2"},
		{"many", strings.Repeat("?,", 11) + "?", "$1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12"},
		{"string", "SELECT '?', ? WHERE a = 'it''s ?'", "SELECT '?', $1 WHERE a = 'it''s ?'"},
		{"escape string", `SELECT E'\'?', ?`, `SELECT E'\'?', $1`},
		{"plain backslash", `SELECT 'a\', ?`, `SELECT 'a\', $1`},
		{"identifier", `SELECT "a?""b" FROM t WHERE x = ?`, `SELECT "a?""b" FROM t WHERE x = $1`},
		{"line comment", "SELECT ? -- why?\n, ?", "SELECT $1 -- why?\n, $2"},
		{"block comment", "SELECT /* a /* ? */ ? */ ?", "SELECT /* a /* ? */ ? */ $1"},
		{"dollar", "SELECT $$?$$, $tag$ ? $tag$, ?", "SELECT $$?$$, $tag$ ? $tag$, $1"},
		{"positional", "SELECT $1, ?", "SELECT $1, $1"},
		{"unicode", "SELECT 'é?', ? -- ü", "SELECT 'é?', $1 -- ü"},
		{"unterminated", "SELECT ?, 'a?", "SELECT $1, 'a?"},
	} {
		if got := Postgres.Rebind(tc.in); got != tc.want {
			t.Errorf("%s: Rebind(%q) = %q, want %q", tc.name, tc.in, got, tc.want)
		}
	}
	for _, d := range []Dialect{MySQL(nil), SQLite, {}} {
		const query = "SELECT ?, '?' WHERE a = ?"
		if got := d.Rebind(query); got != query {
			t.Errorf("%s: Rebind = %q", d.Name(), got)
		}
	}
}

func TestClassifyRaw(t *testing.T) {
	if (Dialect{}).Classify(pgState("23505")) != Other || Postgres.Classify(nil) != Other {
		t.Error("classified without a classifier or error")
	}
	// An error that passed through cask still classifies by its cause.
	db := &DB{dialect: Postgres}
	err := db.driverError("insert", "users", fmt.Errorf("pgx: %w", pgState("23505")))
	if !errors.Is(err, ErrConflict) || Postgres.Classify(err) != Conflict {
		t.Errorf("wrapped conflict: %v", err)
	}
	mysqlDeadlock := MySQL(func(err error) Class {
		if err.Error() == "1213" {
			return Retryable
		}
		return Other
	})
	if mysqlDeadlock.Classify(errors.New("1213")) != Retryable {
		t.Error("MySQL classifier not used")
	}
}

func TestTimeArg(t *testing.T) {
	zone := time.FixedZone("UTC+2", 2*60*60)
	at := time.Date(2026, 12, 18, 10, 30, 0, 123456789, zone)
	for _, d := range []Dialect{Postgres, MySQL(nil), SQLite} {
		if got := d.TimeArg(time.Time{}); got != nil {
			t.Errorf("%s: zero time = %v", d.Name(), got)
		}
	}
	for _, d := range []Dialect{Postgres, MySQL(nil)} {
		if got, ok := d.TimeArg(at).(time.Time); !ok || !got.Equal(at) || got.Location() != time.UTC {
			t.Errorf("%s: TimeArg = %v", d.Name(), got)
		}
	}
	if got := SQLite.TimeArg(at); got != at.UnixMicro() {
		t.Errorf("sqlite: TimeArg = %v", got)
	}
}

func TestScanTime(t *testing.T) {
	at := time.Date(2026, 12, 18, 10, 30, 0, 123456000, time.UTC)
	local := at.In(time.FixedZone("UTC-5", -5*60*60))
	for _, tc := range []struct {
		src  any
		want time.Time
	}{{nil, time.Time{}}, {local, at}, {at.UnixMicro(), at}} {
		got := time.Now()
		if err := ScanTime(&got).Scan(tc.src); err != nil || !got.Equal(tc.want) || got.Location() != time.UTC {
			t.Errorf("Scan(%v) = %v, %v", tc.src, got, err)
		}
	}
	var got time.Time
	if err := ScanTime(&got).Scan("2026"); err == nil {
		t.Error("scanned a string")
	}
}

// A row struct with Time fields reads and writes a table with integer
// timestamps, through handwritten SQL and through Table.
func TestTimeFieldSQLite(t *testing.T) {
	type job struct {
		ID   int `db:",pk"`
		Due  Time
		Done Time
	}
	db, err := New(sqlitePool(t), Config{Dialect: SQLite})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if _, err := db.Exec(ctx, "CREATE TABLE jobs (id INTEGER PRIMARY KEY, due INTEGER NOT NULL, done INTEGER)"); err != nil {
		t.Fatal(err)
	}
	due := time.Date(2026, 12, 23, 10, 0, 0, 123456000, time.FixedZone("UTC+2", 2*60*60))
	jobs := db.Table[job]("jobs")
	if err := jobs.Insert(ctx, &job{ID: 1, Due: Time{due}}); err != nil {
		t.Fatal(err)
	}
	stored, err := db.Get[int64](ctx, "SELECT due FROM jobs WHERE done IS NULL")
	if err != nil || stored != due.UnixMicro() {
		t.Fatalf("stored %d, %v", stored, err)
	}
	want := job{ID: 1, Due: Time{due.UTC()}}
	rows, err := db.List[job](ctx, "SELECT * FROM jobs WHERE due <= @now", Args{"now": Time{due}})
	if err != nil || len(rows) != 1 || rows[0] != want {
		t.Fatalf("List = %+v, %v", rows, err)
	}
	type filter struct{ Due Time }
	if got, err := jobs.Find(ctx, filter{Time{due}}); err != nil || len(got) != 1 || got[0] != want {
		t.Fatalf("Find = %+v, %v", got, err)
	}
	// The caller's arguments keep their Time.
	args := []any{Time{due}}
	if bound, err := db.parameters(args); err != nil || bound[0] != due.UnixMicro() || args[0] != any(Time{due}) {
		t.Errorf("parameters = %v, %v; caller's %v", bound, err, args)
	}
	// A Time reads NULL as the zero time, so pages cannot sort by one.
	if _, err := jobs.Page(ctx, nil, Order("due", "due")); !errors.Is(err, ErrBadCursor) {
		t.Errorf("Page by a Time: %v", err)
	}
	if err := (&Time{}).Scan("2026"); err == nil {
		t.Error("scanned a string")
	}
	if _, err := db.Pool().ExecContext(ctx, "UPDATE jobs SET due = ?", Time{due}); err == nil {
		t.Error("database/sql accepted a Time without its dialect")
	}
}
