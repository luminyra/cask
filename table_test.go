package cask

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/luminyra/fp"
)

type goldenUser struct {
	ID      uuid.UUID `db:",pk"`
	Tenant  uuid.UUID `db:"tenant_id"`
	Name    string
	Email   string
	Status  string
	Phone   fp.Option[string]
	Profile JSON[map[string]string]
	Version int64     `db:",version"`
	Created time.Time `db:"created_at,created"`
	Updated time.Time `db:"updated_at,updated"`
}

func TestTableGolden(t *testing.T) {
	for _, tc := range []struct {
		d    Dialect
		file string
	}{{Postgres, "postgres"}, {MySQL(nil), "mysql"}, {SQLite, "sqlite"}} {
		t.Run(tc.file, func(t *testing.T) {
			db, err := New(sqlitePool(t), Config{Dialect: tc.d})
			if err != nil {
				t.Fatal(err)
			}
			table := db.Table[goldenUser]("users")
			p, err := table.compileUpsert([]UpsertOption{OnConflict("email")})
			if err != nil {
				t.Fatal(err)
			}
			type userFilter struct {
				Tenant  uuid.UUID `db:"tenant_id"`
				Status  fp.Option[string]
				Keyword fp.Option[string] `db:"name,icontains"`
			}
			tenant, id := uuid.NewV7(), uuid.NewV7()
			o := Order("-created_at", "created_at", "name")
			find, args, err := table.findSQL(t.Context(), userFilter{tenant, fp.Some("active"), fp.Some("ada")}, []FindOption{o, Limit(20)}, false)
			if err != nil || !reflect.DeepEqual(args, []any{tenant, fp.Some("active"), "%ada%", 20}) {
				t.Fatal(find, args, err)
			}
			order, err := table.sortOrder(o)
			if err != nil {
				t.Fatal(err)
			}
			created := time.Unix(42, 0).UTC()
			cursor, err := table.encodeCursor(&goldenUser{ID: id, Created: created}, order)
			if err != nil {
				t.Fatal(err)
			}
			page, args, err := table.selectionSQL(t.Context(), userFilter{Tenant: tenant}, selection{limit: 21, hasLimit: true, cursor: cursor, hasAfter: true}, order)
			if err != nil || !reflect.DeepEqual(args, []any{tenant, created, created, created, id, 21}) {
				t.Fatal(page, args, err)
			}
			got := []string{table.insertSQL, table.makeUpdate([]int{table.byName["name"]}), table.upsertSQL(1, p, table.returnUpsert), find, page}
			file, err := os.ReadFile("testdata/" + tc.file + ".sql")
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(strings.TrimSpace(string(file)), "\n")
			for i, q := range got {
				if q != lines[i] {
					t.Errorf("SQL %d\n got %s\nwant %s", i, q, lines[i])
				}
			}
			none, err := table.compileUpsert([]UpsertOption{DoNothing()})
			if err != nil {
				t.Fatal(err)
			}
			suffix := `ON CONFLICT ("id") DO NOTHING`
			if tc.file == "mysql" {
				suffix = "ON DUPLICATE KEY UPDATE `id` = `id`"
			}
			if query := table.upsertSQL(1, none, nil); !strings.HasSuffix(query, suffix) {
				t.Error(query)
			}
		})
	}
}

func TestInvalidTables(t *testing.T) {
	db := sqliteDB(t, Config{})
	valid := db.Table[goldenUser]("users")
	if valid != db.Table[goldenUser]("users") || valid.Name() != "users" || valid == db.Table[goldenUser]("other") {
		t.Fatal("table cache")
	}
	for i, define := range []func(){
		func() { db.Table[int]("users") },
		func() { db.Table[goldenUser]("") },
		func() { db.Table[goldenUser]("a..b") },
		func() { db.Table[goldenUser]("a`b") },
		func() { db.Table[struct{ ID int }]("users") },
		func() {
			db.Table[struct {
				ID int `db:",pk,created"`
			}]("users")
		},
		func() {
			db.Table[struct {
				ID int `db:",pk,pk"`
			}]("users")
		},
		func() {
			db.Table[struct {
				ID int `db:",other"`
			}]("users")
		},
		func() {
			db.Table[struct {
				ID int `db:"bad\x00col,pk"`
			}]("users")
		},
		func() {
			db.Table[struct {
				ID      int `db:",pk"`
				Another int `db:"ID"`
			}]("users")
		},
		func() {
			db.Table[struct {
				ID      int    `db:",pk"`
				Version string `db:",version"`
			}]("users")
		},
		func() {
			db.Table[struct {
				ID int `db:",pk"`
				V1 int `db:",version"`
				V2 int `db:",version"`
			}]("users")
		},
		func() {
			db.Table[struct {
				ID      int    `db:",pk"`
				Created string `db:",created"`
			}]("users")
		},
		func() {
			db.Table[struct {
				ID     int `db:",pk"`
				Nested ScanTenant
			}]("users")
		},
		func() {
			db.Table[struct {
				ID int `db:",pk"`
				*EmbeddedArgs
			}]("users")
		},
		func() {
			db.Table[struct {
				ID     int `db:",pk"`
				Values map[string]int
			}]("users")
		},
	} {
		func() {
			defer func() {
				if recovered := recover(); !strings.HasPrefix(fmt.Sprint(recovered), "cask: table ") {
					t.Errorf("%d panic = %v", i, recovered)
				}
			}()
			define()
		}()
	}
}

type widget struct {
	ID      int64 `db:",pk"`
	Email   string
	Name    string
	Slug    string    `db:",auto"`
	Version uint16    `db:",version"`
	Created time.Time `db:",created"`
	Updated time.Time `db:",updated"`
}

func widgetTable(t testing.TB, db *DB) *Table[widget] {
	t.Helper()
	mustExec(t, db, context.Background(), `CREATE TABLE widgets (
		id INTEGER PRIMARY KEY, email TEXT UNIQUE, name TEXT,
		slug TEXT GENERATED ALWAYS AS (name || '-slug') STORED,
		version INTEGER, created DATETIME, updated DATETIME)`)
	return db.Table[widget]("widgets")
}

func TestTableWrites(t *testing.T) {
	now := time.Date(2026, 12, 9, 1, 2, 3, 456789123, time.FixedZone("test", 3600))
	db := sqliteDB(t, Config{Now: func() time.Time { return now }})
	ctx := t.Context()
	table := widgetTable(t, db)
	row := widget{ID: 1, Email: "ada@example.test", Name: "Ada"}
	if err := table.Insert(ctx, &row); err != nil {
		t.Fatal(err)
	}
	then := now.UTC().Truncate(time.Microsecond)
	if row.Slug != "Ada-slug" || row.Version != 1 || row.Created != then || row.Updated != then {
		t.Fatalf("%+v", row)
	}
	if got, err := table.Get(ctx, row.ID); err != nil || got.ID != row.ID || got.Name != row.Name || !got.Created.Equal(row.Created) {
		t.Fatal(got, err)
	}
	for _, err := range []error{table.Insert(ctx, nil), table.Insert(ctx, &widget{}), table.Update(ctx, nil), table.Delete(ctx)} {
		if !errors.Is(err, ErrInvalid) {
			t.Errorf("invalid operation: %v", err)
		}
	}
	if _, err := table.Get(ctx); !errors.Is(err, ErrInvalid) {
		t.Error(err)
	}
	copy := row
	copy.ID = 2
	if err := table.Insert(ctx, &copy); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}

	now = now.Add(time.Hour)
	stale := row
	row.Name = "Grace"
	row.Email = "not-written@example.test"
	if err := table.Update(ctx, &row, &row.Name); err != nil || row.Version != 2 || row.Slug != "Grace-slug" ||
		row.Updated != now.UTC().Truncate(time.Microsecond) {
		t.Fatal(row, err)
	}
	if got, err := table.Get(ctx, row.ID); err != nil || got.Email != stale.Email || got.Slug != row.Slug {
		t.Fatal(got, err)
	}
	if err := table.Update(ctx, &stale); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	if err := table.Update(ctx, &row); err != nil || row.Version != 3 {
		t.Fatal(row, err)
	}
	for _, fields := range [][]any{{&stale.Name}, {row.Name}, {&row.ID}, {&row.Slug}, {&row.Name, &row.Name}} {
		if err := table.Update(ctx, &row, fields...); !errors.Is(err, ErrInvalid) {
			t.Errorf("update with %v: %v", fields, err)
		}
	}
	if err := table.Delete(ctx, row.ID); err != nil {
		t.Fatal(err)
	}
	if err := table.Delete(ctx, row.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if err := table.Update(ctx, &row); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := table.Get(ctx, row.ID); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if err := table.Insert(ctx, &row); err != nil {
		t.Fatal(err)
	}
	row.Version = 65535
	if err := table.Update(ctx, &row); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
}

func TestUpsertAndBatches(t *testing.T) {
	now := time.Unix(42, 0)
	var batchSizes []int
	db := sqliteDB(t, Config{Now: func() time.Time { return now }, Hook: func(ctx context.Context, s Statement) (context.Context, func(error)) {
		if s.Rows != 0 {
			batchSizes = append(batchSizes, s.Rows)
		}
		return ctx, nil
	}})
	table := widgetTable(t, db)
	ctx := t.Context()
	rows := make([]widget, 1001)
	for i := range rows {
		rows[i] = widget{ID: int64(i + 1), Name: fmt.Sprintf("row%d", i), Email: fmt.Sprintf("%d@example.test", i)}
	}
	if err := table.InsertAll(ctx, rows); err != nil {
		t.Fatal(err)
	}
	for i, row := range rows {
		if row.Slug != row.Name+"-slug" || row.Version != 1 || !row.Created.Equal(now) {
			t.Fatalf("row %d = %+v", i, row)
		}
	}
	if !reflect.DeepEqual(batchSizes, []int{1000, 1}) {
		t.Fatal(batchSizes)
	}
	now = now.Add(time.Hour)
	row := widget{ID: 1, Email: rows[0].Email, Name: "new"}
	if err := table.Upsert(ctx, &row, OnConflict("email"), Set("name")); err != nil || row.Version != 2 || row.Slug != "new-slug" || !row.Created.Equal(rows[0].Created) {
		t.Fatal(row, err)
	}
	row.Name = "ignored"
	if err := table.Upsert(ctx, &row, OnConflict("email"), DoNothing()); err != nil || row.Version != 2 || row.Slug != "new-slug" {
		t.Fatal(row, err)
	}

	batch := []widget{{ID: 2, Email: rows[1].Email, Name: "two"}, {ID: 2000, Email: "new@example.test", Name: "more"}}
	if err := table.UpsertAll(ctx, batch, OnConflict("email")); err != nil || batch[0].Version != 2 || batch[0].Slug != "two-slug" || batch[1].Version != 1 {
		t.Fatal(batch, err)
	}
	batch[0].Name = "ignored"
	if err := table.UpsertAll(ctx, batch, OnConflict("email"), DoNothing()); err != nil || batch[0].Slug != "two-slug" || batch[1].Version != 1 {
		t.Fatal(batch, err)
	}
	for _, opts := range [][]UpsertOption{{DoNothing(), Set("name")}, {OnConflict()}, {OnConflict("missing")}, {Set("unknown")}, {Set("id")}, {OnConflict("email"), Set("email")}, {nil}} {
		if err := table.Upsert(ctx, &row, opts...); !errors.Is(err, ErrInvalid) {
			t.Errorf("options %v: %v", opts, err)
		}
	}
	if err := table.Upsert(ctx, nil); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if err := table.InsertAll(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if err := table.UpsertAll(ctx, nil); err != nil {
		t.Fatal(err)
	}
	for _, tc := range [][]widget{
		{{ID: 5000, Email: "extra@example.test", Name: "a"}, {ID: 5001, Email: row.Email, Name: "b"}},
		{{ID: 5000, Email: "extra@example.test", Name: "a"}, {ID: 0, Email: row.Email, Name: "b"}},
	} {
		err := table.InsertAll(ctx, tc)
		if !errors.Is(err, ErrConflict) && !errors.Is(err, ErrInvalid) {
			t.Fatal(err)
		}
		if _, err := table.Get(ctx, 5000); !errors.Is(err, ErrNotFound) {
			t.Fatal("batch leaked a row", err)
		}
	}
}

func TestAutoPrimaryKeyAndPlainRows(t *testing.T) {
	db := sqliteDB(t, Config{})
	ctx := t.Context()
	type generated struct {
		ID   int `db:",pk,auto"`
		Name string
	}
	mustExec(t, db, ctx, "CREATE TABLE auto_key (id INTEGER PRIMARY KEY, name TEXT)")
	table := db.Table[generated]("auto_key")
	one := generated{Name: "one"}
	if err := table.Insert(ctx, &one); err != nil || one.ID != 1 {
		t.Fatal(one, err)
	}
	batch := []generated{{Name: "two"}, {Name: "three"}}
	if err := table.InsertAll(ctx, batch); err != nil || batch[0].ID != 0 || batch[1].ID != 0 {
		t.Fatal(batch, err)
	}
	type defaults struct {
		ID int `db:",pk,auto"`
	}
	mustExec(t, db, ctx, "CREATE TABLE defaults (id INTEGER PRIMARY KEY)")
	def := db.Table[defaults]("defaults")
	var d defaults
	if err := def.Upsert(ctx, &d); err != nil || d.ID != 1 {
		t.Fatal(d, err)
	}
	if err := def.UpsertAll(ctx, []defaults{{}, {}}); err != nil {
		t.Fatal(err)
	}
	if err := def.Update(ctx, &d); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	type plain struct {
		ID    int `db:",pk"`
		Value string
	}
	mustExec(t, db, ctx, "CREATE TABLE plain (id INTEGER PRIMARY KEY, value TEXT)")
	p := db.Table[plain]("plain")
	record := plain{1, "one"}
	if err := p.Insert(ctx, &record); err != nil {
		t.Fatal(err)
	}
	record.Value = "two"
	if err := p.Update(ctx, &record); err != nil {
		t.Fatal(err)
	}
	if err := p.Upsert(ctx, &record, DoNothing()); err != nil {
		t.Fatal(err)
	}
	if got, err := p.Get(ctx, 1); err != nil || got != record {
		t.Fatal(got, err)
	}
	if err := p.Update(ctx, &plain{ID: 2}); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

func TestQuotedTableColumn(t *testing.T) {
	db := sqliteDB(t, Config{})
	ctx := t.Context()
	mustExec(t, db, ctx, `CREATE TABLE items ("key name" INTEGER PRIMARY KEY, "label ""text""" TEXT)`)
	type item struct {
		Key   int    `db:"key name,pk"`
		Label string `db:"label \"text\""`
	}
	table := db.Table[item]("items")
	row := item{Key: 1, Label: "quoted"}
	if err := table.Insert(ctx, &row); err != nil {
		t.Fatal(err)
	}
	if got, err := table.Get(ctx, 1); err != nil || got != row {
		t.Fatal(got, err)
	}
}

func TestBatchPrimaryKeyConflict(t *testing.T) {
	db := sqliteDB(t, Config{})
	table := widgetTable(t, db)
	rows := []widget{{ID: 1, Email: "first@example.test"}, {ID: 1, Email: "second@example.test"}}
	err := table.InsertAll(t.Context(), rows)
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("InsertAll = %v, want ErrConflict", err)
	}
	driverErr, ok := errors.AsType[interface {
		error
		Code() int
	}](err)
	if !ok || driverErr.Code() != 1555 {
		t.Fatalf("driver primary-key violation missing from %v", err)
	}
	if n, err := table.Count(t.Context(), nil); n != 0 || err != nil {
		t.Fatal(n, err)
	}
}

func TestDoNothingWithOnlyUpdatedTimestamp(t *testing.T) {
	original := time.Unix(42, 0).UTC()
	now := original
	db := sqliteDB(t, Config{Now: func() time.Time { return now }})
	ctx := t.Context()
	mustExec(t, db, ctx, "CREATE TABLE stamps (id INTEGER PRIMARY KEY, updated DATETIME NOT NULL)")
	type stamp struct {
		ID      int       `db:",pk"`
		Updated time.Time `db:",updated"`
	}
	table := db.Table[stamp]("stamps")
	if err := table.Insert(ctx, &stamp{ID: 1}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Hour)
	single := stamp{ID: 1}
	if err := table.Upsert(ctx, &single, DoNothing()); err != nil || !single.Updated.Equal(original) {
		t.Errorf("Upsert = %+v, %v; want timestamp %v", single, err, original)
	}
	rows := []stamp{{ID: 1}, {ID: 2}}
	if err := table.UpsertAll(ctx, rows, DoNothing()); err != nil || !rows[0].Updated.Equal(original) || !rows[1].Updated.Equal(now) {
		t.Errorf("UpsertAll = %+v, %v; want timestamps %v and %v", rows, err, original, now)
	}
}

// Without RETURNING, as on MySQL or with a generated primary key, UpsertAll
// reads auto, created and version back by conflict key instead of leaving
// the values of a new row in rows that updated stored ones.
func TestUpsertAllReloadsWithoutReturning(t *testing.T) {
	type account struct {
		ID      int64 `db:",pk,auto"`
		Tenant  int
		Email   string
		Name    string
		Version int       `db:",version"`
		Created time.Time `db:",created"`
	}
	ctx := t.Context()
	clock := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	db := sqliteDB(t, Config{Now: func() time.Time { return clock }})
	mustExec(t, db, ctx, "CREATE TABLE accounts (id INTEGER PRIMARY KEY AUTOINCREMENT, tenant INTEGER NOT NULL, email TEXT NOT NULL, name TEXT NOT NULL, version INTEGER NOT NULL, created DATETIME NOT NULL, UNIQUE (email), UNIQUE (tenant, email))")
	tbl := db.Table[account]("accounts")
	start := clock
	for _, opts := range [][]UpsertOption{{OnConflict("email")}, {OnConflict("tenant", "email")}} {
		mustExec(t, db, ctx, "DELETE FROM accounts")
		clock = start
		rows := []account{{Tenant: 1, Email: "a@example.com", Name: "a"}, {Tenant: 1, Email: "b@example.com", Name: "b"}}
		for range 3 {
			if err := tbl.UpsertAll(ctx, rows, opts...); err != nil {
				t.Fatal(err)
			}
			clock = clock.Add(time.Hour)
		}
		// A repeated key in one batch updates the row it inserted.
		repeated := []account{{Tenant: 1, Email: "c@example.com", Name: "c1"}, {Tenant: 1, Email: "c@example.com", Name: "c2"}}
		if err := tbl.UpsertAll(ctx, repeated, opts...); err != nil {
			t.Fatal(err)
		}
		stored, err := tbl.Find(ctx, nil, Order("id", "id"))
		if err != nil || len(stored) != 3 {
			t.Fatal(stored, err)
		}
		for i, row := range append(rows, repeated...) {
			want := stored[min(i, 2)]
			if row.ID != want.ID || row.Version != want.Version || !row.Created.Equal(want.Created) {
				t.Errorf("%v row %d: %+v, stored %+v", opts, i, row, want)
			}
		}
		if rows[0].Version != 3 || !rows[0].Created.Equal(start) || repeated[1].Version != 2 {
			t.Errorf("%v: %+v %+v", opts, rows[0], repeated[1])
		}
		kept := []account{{Tenant: 1, Email: "a@example.com", Name: "ignored"}}
		if err := tbl.UpsertAll(ctx, kept, append(opts, DoNothing())...); err != nil || kept[0].ID != rows[0].ID || kept[0].Version != 3 {
			t.Errorf("%v DoNothing: %+v %v", opts, kept[0], err)
		}
	}
}
