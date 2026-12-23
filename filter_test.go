package cask

import (
	"cmp"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/luminyra/fp"
)

type product struct {
	ID       int `db:",pk"`
	Name     string
	Rank     int
	Category fp.Option[string]
	Version  int `db:",version"`
}

func productTable(t testing.TB, db *DB) *Table[product] {
	t.Helper()
	mustExec(t, db, context.Background(), "CREATE TABLE products (id INTEGER PRIMARY KEY, name TEXT, rank INTEGER, category TEXT, version INTEGER)")
	return db.Table[product]("products")
}

func TestFilters(t *testing.T) {
	db := sqliteDB(t, Config{})
	tbl := productTable(t, db)
	ctx := t.Context()
	if err := tbl.InsertAll(ctx, []product{{ID: 1, Name: `A%_\Z`, Rank: 0}, {ID: 2, Name: "Book", Rank: 2, Category: fp.Some("paper")}, {ID: 3, Name: "booklet", Rank: 2}}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		label string
		value any
		keys  []int
	}{
		{"eq zero", struct{ Rank int }{}, []int{1}},
		{"ne", struct {
			Rank int `db:"rank,ne"`
		}{0}, []int{2, 3}},
		{"lt", struct {
			Rank int `db:"rank,lt"`
		}{2}, []int{1}},
		{"lte", struct {
			Rank int `db:"rank,lte"`
		}{2}, []int{1, 2, 3}},
		{"gt", struct {
			Rank int `db:"rank,gt"`
		}{0}, []int{2, 3}},
		{"gte", struct {
			Rank int `db:"rank,gte"`
		}{2}, []int{2, 3}},
		{"in", struct {
			IDs []int `db:"id,in"`
		}{[]int{1, 3}}, []int{1, 3}},
		{"contains escapes", struct {
			Text fp.Option[string] `db:"name,contains"`
		}{fp.Some(`%_\`)}, []int{1}},
		{"prefix", struct {
			Text string `db:"name,prefix"`
		}{"A%"}, []int{1}},
		{"suffix", struct {
			Text string `db:"name,suffix"`
		}{`\Z`}, []int{1}},
		{"icontains", struct {
			Text string `db:"name,icontains"`
		}{"OOK"}, []int{2, 3}},
		{"iprefix", struct {
			Text string `db:"name,iprefix"`
		}{"BOOK"}, []int{2, 3}},
		{"isuffix", struct {
			Text string `db:"name,isuffix"`
		}{"LET"}, []int{3}},
		{"null", struct {
			Null fp.Option[bool] `db:"category,null"`
		}{fp.Some(true)}, []int{1, 3}},
		{"not null", struct {
			Null fp.Option[bool] `db:"category,null"`
		}{fp.Some(false)}, []int{2}},
		{"optional", struct {
			Category fp.Option[string]
			ID       *int
		}{}, []int{1, 2, 3}},
		{"empty in", struct {
			IDs []int `db:"id,in"`
		}{[]int{}}, nil},
		{"nil in", struct {
			IDs []int `db:"id,in"`
		}{}, []int{1, 2, 3}},
		{"empty in through pointer", struct {
			IDs *[]int `db:"id,in"`
		}{&[]int{}}, nil},
		{"nil in through pointer", struct {
			IDs *[]int `db:"id,in"`
		}{new([]int)}, []int{1, 2, 3}},
		{"empty in with omitzero", struct {
			IDs []int `db:"id,in,omitzero"`
		}{[]int{}}, nil},
		{"nil in with omitzero", struct {
			IDs []int `db:"id,in,omitzero"`
		}{}, []int{1, 2, 3}},
		{"nil", nil, []int{1, 2, 3}},
	} {
		t.Run(tc.label, func(t *testing.T) {
			rows, err := tbl.Find(ctx, tc.value)
			var keys []int
			for _, row := range rows {
				keys = append(keys, row.ID)
			}
			if err != nil || !reflect.DeepEqual(keys, tc.keys) {
				t.Fatalf("keys = %v, %v, want %v", keys, err, tc.keys)
			}
		})
	}
	for _, input := range []any{
		1, struct{ Bad string }{}, struct {
			A string `db:"p.name"`
		}{},
		struct {
			ID int `db:"id,bogus"`
		}{}, struct {
			ID int `db:"id,eq,ne"`
		}{},
		struct {
			ID []int `db:"id,eq"`
		}{}, struct {
			ID int `db:"id,in"`
		}{},
		struct {
			ID int `db:"id,prefix"`
		}{}, struct {
			ID bool `db:"id,null"`
		}{},
	} {
		if _, err := tbl.Find(ctx, input); !errors.Is(err, ErrInvalid) {
			t.Errorf("invalid filter %+v: %v", input, err)
		}
	}
	filter := struct {
		ID int `db:"p.id"`
	}{2}
	if name, err := db.Get[string](ctx, "SELECT p.name FROM products p WHERE @where ORDER BY @order",
		Args{"where": Where(filter), "order": Sorts{"name": " p.name "}.Order("name")}); err != nil || name != "Book" {
		t.Fatal(name, err)
	}
	if _, err := db.Get[string](ctx, "SELECT name FROM products ORDER BY @order", Args{"order": Order("", "name")}); !errors.Is(err, ErrBadOrder) {
		t.Fatal("empty ordering in SQL:", err)
	}
	for _, d := range []Dialect{Postgres, MySQL(nil), SQLite} {
		if query, _, err := bindSQL(ctx, d, "SELECT 1 WHERE @where", []any{Args{"where": Where(nil)}}); err != nil || query != "SELECT 1 WHERE "+d.trueSQL() {
			t.Fatal(query, err)
		}
	}
	bad := Where(struct {
		ID int `db:"name) DELETE"`
	}{1})
	if _, _, err := bindSQL(ctx, SQLite, "SELECT @p", []any{Args{"p": bad}}); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
}

func TestFilteredChanges(t *testing.T) {
	db := sqliteDB(t, Config{})
	tbl := productTable(t, db)
	ctx := t.Context()
	input := product{ID: 1, Name: "first"}
	if err := tbl.Insert(ctx, &input); err != nil {
		t.Fatal(err)
	}
	key := struct{ ID int }{1}
	if n, err := tbl.Count(ctx, key); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	if found, err := tbl.Exists(ctx, struct{ ID int }{2}); found || err != nil {
		t.Fatal(found, err)
	}
	if n, err := tbl.UpdateWhere(ctx, key, Args{"rank": 7, "name": "new"}); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	if row, err := tbl.First(ctx, key); row.Version != 2 || row.Rank != 7 || row.Name != "new" || err != nil {
		t.Fatal(row, err)
	}
	if _, err := tbl.UpdateWhere(ctx, nil, Args{"rank": 2}); !errors.Is(err, ErrEmptyFilter) {
		t.Fatal(err)
	}
	if _, err := tbl.DeleteWhere(ctx, nil); !errors.Is(err, ErrEmptyFilter) {
		t.Fatal(err)
	}
	if _, err := tbl.UpdateWhere(ctx, key, Args{"id": 2}); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := tbl.UpdateWhere(ctx, key, Args{"rank": 1, "RANK": 2}); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if n, err := tbl.DeleteWhere(ctx, key); n != 1 || err != nil {
		t.Fatal(n, err)
	}
	if _, err := tbl.First(ctx, key); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := tbl.Count(ctx, 5); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := tbl.Exists(ctx, 5); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := tbl.DeleteWhere(ctx, 5); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := tbl.UpdateWhere(ctx, 5, Args{"rank": 2}); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
}

// An empty in list beside another condition must not widen a bulk change to
// every row the other condition matches.
func TestEmptyInFilter(t *testing.T) {
	db := sqliteDB(t, Config{})
	tbl := productTable(t, db)
	ctx := t.Context()
	if err := tbl.InsertAll(ctx, []product{{ID: 1, Rank: 7}, {ID: 2, Rank: 7}, {ID: 3, Rank: 8}}); err != nil {
		t.Fatal(err)
	}
	type filter struct {
		Rank int
		IDs  []int `db:"id,in"`
	}
	for _, empty := range []any{filter{7, []int{}}, Args{"rank": 7, "id": []int{}}} {
		if n, err := tbl.UpdateWhere(ctx, empty, Args{"name": "changed"}); n != 0 || err != nil {
			t.Fatalf("update %+v = %d, %v", empty, n, err)
		}
		if n, err := tbl.DeleteWhere(ctx, empty); n != 0 || err != nil {
			t.Fatalf("delete %+v = %d, %v", empty, n, err)
		}
		if n, err := tbl.Count(ctx, empty); n != 0 || err != nil {
			t.Fatalf("count %+v = %d, %v", empty, n, err)
		}
		if page, err := tbl.Page(ctx, empty); len(page.Items) != 0 || err != nil {
			t.Fatalf("page %+v = %v, %v", empty, page.Items, err)
		}
	}
	if n, err := tbl.Count(ctx, filter{Rank: 7}); n != 2 || err != nil {
		t.Fatal("nil in list:", n, err)
	}
	for _, d := range []Dialect{Postgres, MySQL(nil), SQLite} {
		query, _, err := bindSQL(ctx, d, "SELECT 1 WHERE @where", []any{Args{"where": Where(filter{7, []int{}})}})
		if want := `SELECT 1 WHERE (` + d.qualified("rank") + ` = `; err != nil || !strings.HasPrefix(query, want) || !strings.HasSuffix(query, " AND "+d.falseSQL()+")") {
			t.Fatal(query, err)
		}
	}
}

func TestOrderAndLocks(t *testing.T) {
	db := sqliteDB(t, Config{})
	tbl := productTable(t, db)
	ctx := t.Context()
	rows := []product{{ID: 1, Name: "a", Rank: 5}, {ID: 2, Name: "B", Rank: 3}, {ID: 3, Name: "c", Rank: 3}}
	if err := tbl.InsertAll(ctx, rows); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		spec    string
		allowed []string
	}{
		{"unknown", []string{"id"}}, {"id,-id", []string{"id"}}, {"", nil}, {"", []string{"-"}},
		{"", []string{"invalid,key"}}, {"", []string{"key="}}, {"", []string{"created=created_at"}}, {"", []string{"a b"}},
		{"name,", []string{"name"}}, {"-id", []string{"-id"}},
	} {
		if err := Order(test.spec, test.allowed...).Err(); !errors.Is(err, ErrBadOrder) {
			t.Error(test, err)
		}
		if _, err := tbl.Find(ctx, nil, Order(test.spec, test.allowed...)); !errors.Is(err, ErrBadOrder) {
			t.Error(test, err)
		}
	}
	for _, sorts := range []Sorts{nil, {"-rank": "rank"}, {"rank": " "}, {"rank,id": "rank"}} {
		if err := sorts.Order("rank").Err(); !errors.Is(err, ErrBadOrder) {
			t.Error(sorts, err)
		}
	}
	if err := (Sorts{"top": "rank", "id": "id"}).Order("missing").Err(); err == nil || !strings.Contains(err.Error(), "allowed keys: id, top") {
		t.Error("sorted keys in message:", err)
	}
	if got, err := tbl.First(ctx, nil, Sorts{"top": "rank"}.Order("-top")); err != nil || got.ID != 1 {
		t.Error("aliased key:", got, err)
	}
	for _, opt := range []FindOption{Order("bad", "bad"), Sorts{"a": "id", "b": "ID"}.Order("a,b"), Offset(-1), Limit(-1), nil, SkipLocked()} {
		if _, err := tbl.Find(ctx, nil, opt); !errors.Is(err, ErrBadOrder) && !errors.Is(err, ErrInvalid) {
			t.Error(err)
		}
	}
	for _, d := range []Dialect{Postgres, SQLite, MySQL(nil)} {
		fake, err := New(sqlitePool(t), Config{Dialect: d})
		if err != nil {
			t.Fatal(err)
		}
		fakeTable := fake.Table[product]("products")
		if err := fake.Tx(ctx, func(in context.Context) error {
			for _, opt := range []FindOption{ForUpdate(), SkipLocked()} {
				query, _, err := fakeTable.findSQL(in, nil, []FindOption{Order("rank, -id", "rank", "id"), Offset(1), opt}, false)
				want := " FOR UPDATE"
				if opt == SkipLocked() {
					want += " SKIP LOCKED"
				}
				if err != nil || ((d.engine != sqlite) != strings.HasSuffix(query, want)) {
					t.Fatalf("%s %v", query, err)
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := tbl.First(ctx, nil, Order(cmp.Or("", "-rank"), "rank"), Offset(1)); got.ID != 2 || err != nil {
		t.Fatal(got, err)
	}
	// An empty spec or a zero Ordering sorts by primary key.
	for _, opt := range []FindOption{Order("", "rank"), Ordering{}} {
		if got, err := tbl.First(ctx, nil, opt); got.ID != 1 || err != nil {
			t.Fatal(got, err)
		}
	}
	if err := Order("", "rank").Err(); err != nil {
		t.Fatal(err)
	}
	for row, err := range tbl.All(ctx, nil, Order("rank", "rank")) {
		if row.ID != 2 || err != nil {
			t.Fatal(row, err)
		}
		break
	}
	for _, err := range tbl.All(ctx, nil, Limit(-1)) {
		if !errors.Is(err, ErrInvalid) {
			t.Fatal(err)
		}
	}
	if _, _, err := bindSQL(ctx, SQLite, "SELECT @sort", []any{Args{"sort": Ordering{}}}); !errors.Is(err, ErrBadOrder) {
		t.Fatal(err)
	}
}

func TestCursorPagination(t *testing.T) {
	db := sqliteDB(t, Config{})
	tbl := productTable(t, db)
	ctx := t.Context()
	rows := []product{{ID: 1, Name: "a", Rank: 1}, {ID: 2, Name: "B", Rank: 3}, {ID: 3, Name: "c", Rank: 3}, {ID: 4, Name: "d", Rank: 1}, {ID: 5, Name: "e", Rank: 2}}
	if err := tbl.InsertAll(ctx, rows); err != nil {
		t.Fatal(err)
	}
	order := Order("-rank", "rank")
	var got []product
	var first string
	opts := []FindOption{order, Limit(2)}
	for range 4 {
		page, err := tbl.Page(ctx, nil, opts...)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, page.Items...)
		if first == "" {
			first = page.Next
		}
		if page.Next == "" {
			break
		}
		opts = []FindOption{order, Limit(2), After(page.Next)}
	}
	want, err := tbl.Find(ctx, nil, order)
	if err != nil || !reflect.DeepEqual(got, want) || len(got) != 5 {
		t.Fatal(got, want, err)
	}
	// An empty cursor is the first page, and it does not conflict with Offset.
	if page, err := tbl.Page(ctx, nil, order, Limit(2), After("")); err != nil || page.Next != first || !reflect.DeepEqual(page.Items, want[:2]) {
		t.Fatal(page, err)
	}
	if rows, err := tbl.Find(ctx, nil, order, After(""), Offset(4)); err != nil || !reflect.DeepEqual(rows, want[4:]) {
		t.Fatal(rows, err)
	}
	if page, err := tbl.Page(ctx, nil); err != nil || len(page.Items) != 5 || page.Next != "" {
		t.Fatal(page, err)
	}
	if page, err := tbl.Page(ctx, nil, Limit(0)); err != nil || len(page.Items) != 0 {
		t.Fatal(page, err)
	}
	key, err := base64.RawURLEncoding.DecodeString(first)
	if err != nil {
		t.Fatal(err)
	}
	var decoded encodedCursor
	if err := json.Unmarshal(key, &decoded); err != nil {
		t.Fatal(err)
	}
	makeToken := func(keys ...string) string {
		token := encodedCursor{Fingerprint: decoded.Fingerprint}
		for _, k := range keys {
			token.Keys = append(token.Keys, jsontext.Value(k))
		}
		body, err := json.Marshal(token)
		if err != nil {
			t.Fatal(err)
		}
		return base64.RawURLEncoding.EncodeToString(body)
	}
	for _, cursor := range []string{"?", first[:len(first)/2], makeToken("1"), makeToken("null", "2"), makeToken(`"invalid"`, "2")} {
		if _, err := tbl.Page(ctx, nil, order, After(cursor)); !errors.Is(err, ErrBadCursor) {
			t.Error(cursor, err)
		}
	}
	for _, find := range [][]FindOption{{Order("rank", "rank"), After(first)}, {Order("category", "category")}, {Order("missing", "missing")}, {order, After(first), Offset(0)}, {Limit(math.MaxInt)}} {
		if _, err := tbl.Page(ctx, nil, find...); err == nil {
			t.Error("invalid page accepted")
		}
	}
}

func TestArgsFilters(t *testing.T) {
	db := sqliteDB(t, Config{})
	tbl := productTable(t, db)
	ctx := t.Context()
	if err := tbl.InsertAll(ctx, []product{{ID: 1, Name: "a", Rank: 1}, {ID: 2, Name: "b", Rank: 2, Category: fp.Some("paper")}, {ID: 3, Name: "c", Rank: 2}}); err != nil {
		t.Fatal(err)
	}
	ids := func(rows []product, err error) []int {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		var got []int
		for _, row := range rows {
			got = append(got, row.ID)
		}
		return got
	}
	for _, test := range []struct {
		filter Args
		want   []int
	}{
		{Args{"rank": 2}, []int{2, 3}},
		{Args{"RANK": 2, "name": "c"}, []int{3}},
		{Args{"id": []int{1, 3}}, []int{1, 3}},
		{Args{"id": []int{}}, nil},
		{Args{"category": nil}, []int{1, 3}},
		{Args{"category": fp.None[string]()}, []int{1, 3}},
		{Args{"category": fp.Some("paper")}, []int{2}},
		{Args{"category": (*string)(nil)}, []int{1, 3}},
		{Args{}, []int{1, 2, 3}},
	} {
		if got := ids(tbl.Find(ctx, test.filter)); !slices.Equal(got, test.want) {
			t.Errorf("%v: got %v, want %v", test.filter, got, test.want)
		}
	}
	if n, err := tbl.Count(ctx, Args{"rank": 2}); n != 2 || err != nil {
		t.Fatal(n, err)
	}
	if n, err := tbl.UpdateWhere(ctx, Args{"id": []int{}}, Args{"name": "none"}); n != 0 || err != nil {
		t.Fatal(n, err)
	}
	if _, err := tbl.DeleteWhere(ctx, Args{}); !errors.Is(err, ErrEmptyFilter) {
		t.Fatal(err)
	}
	for _, bad := range []Args{{"missing": 1}, {"rank": Where(nil)}} {
		if _, err := tbl.Find(ctx, bad); !errors.Is(err, ErrInvalid) {
			t.Error(bad, err)
		}
	}
	name, err := db.Get[string](ctx, "SELECT p.name FROM products p WHERE @where", Args{"where": Where(Args{"p.rank": 1})})
	if err != nil || name != "a" {
		t.Fatal(name, err)
	}
	if _, err := db.Get[string](ctx, "SELECT name FROM products WHERE @where", Args{"where": Where(Args{"bad-name": 1})}); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	for _, d := range []Dialect{Postgres, SQLite} {
		query, args, err := bindSQL(ctx, d, "SELECT 1 WHERE @where", []any{Args{"where": Where(Args{"b": []int{}, "a": []int{1, 2}})}})
		want := "SELECT 1 WHERE (\"a\" IN ($1, $2) AND FALSE)"
		if d.engine == sqlite {
			want = "SELECT 1 WHERE (\"a\" IN (?, ?) AND 1=0)"
		}
		if err != nil || query != want || len(args) != 2 {
			t.Errorf("%s: %s %v %v", d.Name(), query, args, err)
		}
	}
}

type stamp struct{ at int }

func (s stamp) IsZero() bool { return s.at < 0 }

func (s stamp) Value() (driver.Value, error) { return int64(s.at), nil }

func TestOmitZeroFilters(t *testing.T) {
	db := sqliteDB(t, Config{})
	tbl := productTable(t, db)
	ctx := t.Context()
	if err := tbl.InsertAll(ctx, []product{{ID: 1, Name: "", Rank: 0}, {ID: 2, Name: "Book", Rank: 2}}); err != nil {
		t.Fatal(err)
	}
	type filter struct {
		Name    string  `db:",omitzero"`
		Prefix  string  `db:"name,prefix,omitzero"`
		Rank    *int    `db:",omitzero"`
		Version stamp   `db:",gte,omitzero"`
		IDs     []int   `db:"id,in,omitzero"`
		Exact   float64 `db:"rank"`
	}
	zero := 0
	for _, test := range []struct {
		filter filter
		want   []int
	}{
		{filter{}, []int{1}},
		{filter{Version: stamp{-1}, Exact: 2}, []int{2}},
		{filter{Name: "Book", Exact: 2}, []int{2}},
		{filter{Prefix: "Bo", Exact: 2}, []int{2}},
		{filter{Rank: &zero}, []int{1}},
		{filter{IDs: []int{2}, Exact: 2}, []int{2}},
	} {
		rows, err := tbl.Find(ctx, test.filter)
		var got []int
		for _, row := range rows {
			got = append(got, row.ID)
		}
		if err != nil || !slices.Equal(got, test.want) {
			t.Errorf("%+v: got %v, %v; want %v", test.filter, got, err, test.want)
		}
	}
	type twice struct {
		Name string `db:",omitzero,omitzero"`
	}
	type operators struct {
		Name string `db:",prefix,omitzero,suffix"`
	}
	for _, bad := range []any{twice{}, operators{}} {
		if _, err := tbl.Find(ctx, bad); !errors.Is(err, ErrInvalid) {
			t.Error(bad, err)
		}
	}
}

// A sort field that can hold NULL is rejected before the query, whether or
// not any row holds NULL, rather than failing on some pages or skipping rows.
func TestPageRejectsNullableSortFields(t *testing.T) {
	type ranked struct {
		ID    int `db:",pk"`
		Rank  *int
		Score sql.NullInt64
		Name  JSON[string]
	}
	db := sqliteDB(t, Config{})
	ctx := t.Context()
	mustExec(t, db, ctx, "CREATE TABLE ranked (id INTEGER PRIMARY KEY, rank INTEGER, score INTEGER, name TEXT)")
	tbl := db.Table[ranked]("ranked")
	one := 1
	if err := tbl.InsertAll(ctx, []ranked{{ID: 1, Rank: &one, Score: sql.NullInt64{Int64: 1, Valid: true}}, {ID: 2}}); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"rank", "-rank", "score"} {
		for _, filter := range []any{nil, Args{"id": 1}} {
			if _, err := tbl.Page(ctx, filter, Order(key, "rank", "score"), Limit(1)); !errors.Is(err, ErrBadCursor) {
				t.Errorf("%s %v: %v", key, filter, err)
			}
		}
	}
	if page, err := tbl.Page(ctx, nil, Order("name", "name"), Limit(1)); err != nil || len(page.Items) != 1 {
		t.Fatal("non-nullable Valuer:", page, err)
	}
}

func TestByteFilter(t *testing.T) {
	db := sqliteDB(t, Config{})
	ctx := t.Context()
	mustExec(t, db, ctx, "CREATE TABLE hashes (id INTEGER PRIMARY KEY, hash BLOB)")
	mustExec(t, db, ctx, "INSERT INTO hashes VALUES (1,x'ff'),(2,x'')")
	type row struct {
		ID   int `db:",pk"`
		Hash []byte
	}
	type byHash struct{ Hash []byte }
	tbl := db.Table[row]("hashes")
	if r, err := tbl.First(ctx, byHash{[]byte{}}); err != nil || r.ID != 2 {
		t.Errorf("empty: %v %v", r, err)
	}
	if r, err := tbl.First(ctx, byHash{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("nil: %v %v", r, err)
	}
}

func TestPortableLikeEscape(t *testing.T) {
	for _, d := range []Dialect{MySQL(nil), Postgres, SQLite} {
		f := struct {
			Name string `db:"name,contains"`
		}{`!%_\`}
		sql, args, err := bindSQL(t.Context(), d, "SELECT 1 WHERE @p", []any{Args{"p": Where(f)}})
		if err != nil || !strings.Contains(sql, " ESCAPE '!'") || len(args) != 1 || args[0] != `%!!!%!_\%` {
			t.Errorf("%s %v %v", sql, args, err)
		}
	}
}
func TestBoundedScanPlans(t *testing.T) {
	typ := reflect.TypeFor[int]()
	first, err := planScan(typ, []string{"first"})
	if err != nil {
		t.Fatal(err)
	}
	for i := range 4096 {
		if _, err := planScan(typ, []string{string(rune(i + 100))}); err != nil {
			t.Fatal(err)
		}
	}
	if p, _ := planScan(typ, []string{"first"}); p == first {
		t.Error("old scan plan never evicted")
	}
}

// UpdateWhere writes updated itself, so a value for it is refused rather
// than silently replaced.
func TestUpdateWhereRejectsUpdated(t *testing.T) {
	type stamped struct {
		ID      int `db:",pk"`
		Name    string
		Updated time.Time `db:",updated"`
	}
	db := sqliteDB(t, Config{})
	mustExec(t, db, t.Context(), "CREATE TABLE stamped (id INTEGER PRIMARY KEY, name TEXT, updated DATETIME)")
	tbl := db.Table[stamped]("stamped")
	if _, err := tbl.UpdateWhere(t.Context(), struct{ ID int }{1}, Args{"name": "x", "updated": time.Unix(0, 0)}); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := tbl.UpdateWhere(t.Context(), struct{ ID int }{1}, Args{"name": "x"}); err != nil {
		t.Fatal(err)
	}
}

func TestDurationKeys(t *testing.T) {
	type job struct {
		Wait time.Duration `db:",pk"`
		Name string
	}
	db := sqliteDB(t, Config{})
	ctx := t.Context()
	mustExec(t, db, ctx, "CREATE TABLE jobs (wait INTEGER PRIMARY KEY, name TEXT)")
	jobs := db.Table[job]("jobs")
	// The key of a batch row has the same encoding as that of a cursor.
	if err := jobs.InsertAll(ctx, []job{{-time.Second, "a"}, {time.Second, "b"}, {time.Hour, "c"}}); err != nil {
		t.Fatal(err)
	}
	for order, want := range map[string]string{"wait": "abc", "-wait": "cba", "name,-wait": "abc"} {
		got, cursor := "", ""
		for range 3 {
			page, err := jobs.Page(ctx, nil, Order(order, "wait", "name"), Limit(1), After(cursor))
			if err != nil || len(page.Items) != 1 {
				t.Fatal(order, page, err)
			}
			got, cursor = got+page.Items[0].Name, page.Next
		}
		if got != want || cursor != "" {
			t.Errorf("%s: got %s, want %s, next %q", order, got, want, cursor)
		}
	}
	// Whole seconds as text, or a fraction, are no key that Page wrote.
	order := []tableOrder{{index: jobs.pk[0]}}
	for _, key := range []string{`"1h"`, "1.5", "99999999999999999999"} {
		body, err := json.Marshal(encodedCursor{Fingerprint: jobs.fingerprint(order), Keys: []jsontext.Value{jsontext.Value(key)}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := jobs.Page(ctx, nil, After(base64.RawURLEncoding.EncodeToString(body))); !errors.Is(err, ErrBadCursor) {
			t.Error(key, err)
		}
	}
}

// The condition starts with a plain bound on the first sort column, from
// which a database can start an index scan; it cannot from an OR.
func TestCursorBound(t *testing.T) {
	tbl := productTable(t, sqliteDB(t, Config{}))
	for _, tc := range []struct{ order, want string }{
		{"", `(("id" > ?))`},
		{"rank", `("rank" >= ? AND (("rank" > ?) OR ("rank" = ? AND "id" > ?)))`},
		{"-rank,name", `("rank" <= ? AND (("rank" < ?) OR ("rank" = ? AND "name" > ?) OR ("rank" = ? AND "name" = ? AND "id" > ?)))`},
	} {
		order, err := tbl.sortOrder(Order(tc.order, "rank", "name"))
		if err != nil {
			t.Fatal(err)
		}
		b := statementBuilder{dialect: SQLite}
		tbl.writeCursor(&b, order, []any{1, 2, 3}[:len(order)])
		if b.String() != tc.want {
			t.Errorf("order %q:\n got %s\nwant %s", tc.order, b.String(), tc.want)
		}
	}
}
