package cask

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"strings"
	"testing"
	"uuid"

	"github.com/luminyra/fp"
	"github.com/luminyra/resil"
	_ "modernc.org/sqlite"
)

func sqlitePool(t testing.TB) *sql.DB {
	t.Helper()
	pool, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	pool.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = pool.Close() })
	return pool
}

func sqliteDB(t testing.TB, cfg Config) *DB {
	t.Helper()
	cfg.Dialect = SQLite
	db, err := New(sqlitePool(t), cfg)
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func TestDBConfig(t *testing.T) {
	p := sqlitePool(t)
	for _, tc := range []Config{{}, {Dialect: SQLite, Retry: resil.Retry{Attempts: -1}}, {Dialect: SQLite, Replicas: []*sql.DB{nil}}} {
		if _, err := New(p, tc); !errors.Is(err, ErrInvalid) {
			t.Errorf("invalid config: %v", err)
		}
	}
	if _, err := New(nil, Config{Dialect: SQLite}); !errors.Is(err, ErrInvalid) {
		t.Error(err)
	}
	replica := sqlitePool(t)
	db, err := New(p, Config{Dialect: SQLite, Replicas: []*sql.DB{replica}})
	if err != nil || db.Pool() != p || db.Dialect().Name() != "sqlite" || db.Ping(t.Context()) != nil {
		t.Fatal(db, err)
	}
	if err := replica.Close(); err != nil {
		t.Fatal(err)
	}
	if db.Ping(t.Context()) == nil {
		t.Fatal("failed replica did not fail Ping")
	}
}

type ScanOwner struct{ DisplayName string }
type ScanTenant struct {
	ID    int
	Owner *ScanOwner
}
type ScanRow struct {
	EmbeddedArgs
	Status  fp.Option[string]
	Tenant  *ScanTenant
	Address ScanJoinPart
	Ignored string `db:"-"`
}

func TestQueryMapping(t *testing.T) {
	db := sqliteDB(t, Config{})
	ctx := t.Context()
	row, err := db.Get[ScanRow](ctx, `SELECT 'extra' AS more, 42 AS ID, NULL AS status, 11 AS tenant__id, 'Ada' AS tenant__owner__display_name, 'office' AS address__name`)
	if err != nil || row.ID != 42 || !row.Status.IsNone() || row.Tenant == nil || row.Tenant.ID != 11 ||
		row.Tenant.Owner == nil || row.Tenant.Owner.DisplayName != "Ada" || row.Address.Name != "office" {
		t.Fatalf("%+v: %v", row, err)
	}
	row, err = db.Get[ScanRow](ctx, `SELECT 42 AS id, '' AS status, NULL AS tenant__id, NULL AS tenant__owner__display_name, '' AS address__name`)
	if err != nil || row.Tenant != nil || row.Status != fp.Some("") {
		t.Fatalf("%+v: %v", row, err)
	}
	row, err = db.Get[ScanRow](ctx, `SELECT 42 AS id, NULL AS status, 7 AS tenant__id, NULL AS tenant__owner__display_name, '' AS address__name`)
	if err != nil || row.Tenant.ID != 7 || row.Tenant.Owner != nil {
		t.Fatalf("%+v: %v", row, err)
	}
	if _, err = db.Get[ScanRow](ctx, `SELECT 42 AS id, NULL AS status, NULL AS tenant__id, 'Ada' AS tenant__owner__display_name, '' AS address__name`); !errors.Is(err, ErrInvalid) {
		t.Errorf("partial NULL: %v", err)
	}
	if _, err = db.Get[ScanRow](ctx, "SELECT 42 AS id"); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), `"tenant__id"`) {
		t.Error(err)
	}
	if _, err = db.Get[EmbeddedArgs](ctx, "SELECT 1 AS id, 2 AS ID"); !errors.Is(err, ErrInvalid) {
		t.Error(err)
	}
	if _, err = db.Get[struct{ *EmbeddedArgs }](ctx, "SELECT 1 AS id"); !errors.Is(err, ErrInvalid) {
		t.Error(err)
	}
	if _, err = db.Get[struct {
		ID  int
		Key int `db:"ID"`
	}](ctx, "SELECT 1 AS id"); !errors.Is(err, ErrInvalid) {
		t.Error(err)
	}
	if _, err = db.Get[string](ctx, "SELECT 1, 2"); !errors.Is(err, ErrInvalid) {
		t.Error(err)
	}
	if _, err = db.Get[map[string]any](ctx, "SELECT 1"); !errors.Is(err, ErrInvalid) {
		t.Error(err)
	}

	id := uuid.NewV7()
	if got, err := db.Get[uuid.UUID](ctx, "SELECT @uuid", Args{"uuid": id}); err != nil || got != id {
		t.Fatal(got, err)
	}
	val := JSON[[]int]{V: []int{1, 2}}
	if got, err := db.Get[JSON[[]int]](ctx, "SELECT @json", Args{"json": val}); err != nil || !reflect.DeepEqual(got, val) {
		t.Fatal(got, err)
	}
	if err = val.Scan(nil); err != nil || val.V != nil {
		t.Fatal(val, err)
	}
	if err = val.Scan([]byte("[3]")); err != nil || !reflect.DeepEqual(val.V, []int{3}) {
		t.Fatal(val, err)
	}
	for _, src := range []any{2, "["} {
		if err = val.Scan(src); !errors.Is(err, ErrInvalid) {
			t.Error(err)
		}
	}
	if _, err := (JSON[chan int]{V: make(chan int)}).Value(); !errors.Is(err, ErrInvalid) {
		t.Error(err)
	}
}

func TestRecursiveQueryMapping(t *testing.T) {
	type Node struct {
		ID     int
		Parent *Node
	}
	db := sqliteDB(t, Config{})
	if _, err := db.Get[Node](t.Context(), "SELECT 1 AS id, 2 AS parent__id"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("recursive mapping: %v", err)
	}
}

func TestQueriesAndHooks(t *testing.T) {
	type key struct{}
	var started, finished int
	var last Statement
	db := sqliteDB(t, Config{Hook: func(ctx context.Context, s Statement) (context.Context, func(error)) {
		started++
		last = s
		return context.WithValue(ctx, key{}, true), func(error) { finished++ }
	}})
	ctx := t.Context()
	if _, err := db.Exec(ctx, "CREATE TABLE people (name TEXT UNIQUE)"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, "INSERT INTO people VALUES (@name)", Args{"name": "Ada"}); err != nil {
		t.Fatal(err)
	}
	if last.System != "sqlite" || last.Op != "exec" || strings.Contains(last.SQL, "Ada") || !strings.Contains(last.SQL, "?") {
		t.Fatal(last)
	}
	if _, err := db.Exec(ctx, "INSERT INTO people VALUES (@name)", Args{"name": "Ada"}); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, "INSERT INTO people VALUES (@name)"); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := db.Get[string](ctx, "SELECT name FROM people WHERE 1=0"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := db.Get[int](ctx, "SELECT 1 UNION ALL SELECT 2"); !errors.Is(err, ErrTooManyRows) {
		t.Fatal(err)
	}
	if rows, err := db.List[string](ctx, "SELECT name FROM people WHERE 1=0"); err != nil || rows == nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
	if rows, err := db.List[string](ctx, "SELECT name FROM people"); err != nil || !reflect.DeepEqual(rows, []string{"Ada"}) {
		t.Fatal(rows, err)
	}
	if _, err := db.List[int](ctx, "SELECT 'not numeric'"); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := db.List[int](ctx, "SELECT @missing"); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := db.Get[int](ctx, "SELECT @missing"); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	for value, err := range db.All[string](ctx, "SELECT name FROM people") {
		if err != nil || value != "Ada" || started != finished+1 {
			t.Fatal(value, err, started, finished)
		}
		break
	}
	if db.Pool().Stats().InUse != 0 || started != finished {
		t.Fatal("cursor or hook left open")
	}
	for _, query := range []string{"SELECT @missing", "SELECT from nonexistent", "SELECT x FROM nonexistent"} {
		for _, err := range db.All[string](ctx, query) {
			if err == nil {
				t.Error("expected iteration failure")
			}
		}
	}
	if started != finished {
		t.Fatal("unbalanced hook")
	}
}

// More bound values than the dialect takes fail as invalid input before the
// driver sees them.
func TestParameterLimit(t *testing.T) {
	db := sqliteDB(t, Config{})
	ctx := t.Context()
	tbl := productTable(t, db)
	ids := make([]int, SQLite.parameterLimit()+1)
	for i := range ids {
		ids[i] = i
	}
	if _, err := tbl.Find(ctx, Args{"id": ids}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "32767 bound values exceed the sqlite limit of 32766") {
		t.Fatal(err)
	}
	if _, err := tbl.DeleteWhere(ctx, Args{"id": ids}); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if rows, err := tbl.Find(ctx, Args{"id": ids[:len(ids)-1]}); err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
}

type scanBase struct {
	ID   int
	Name string
}

func TestQueryUnexportedEmbedded(t *testing.T) {
	db := sqliteDB(t, Config{})
	row, err := db.Get[struct {
		scanBase
		Extra int
	}](t.Context(), "SELECT 1 AS id, 'Ada' AS name, 2 AS extra")
	if err != nil || row.ID != 1 || row.Name != "Ada" || row.Extra != 2 {
		t.Fatalf("%+v: %v", row, err)
	}
	if _, err = db.Get[struct{ *scanBase }](t.Context(), "SELECT 1 AS id"); !errors.Is(err, ErrInvalid) {
		t.Errorf("embedded pointer: %v", err)
	}
}
