package cask

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
	"uuid"

	"github.com/luminyra/fp"
)

type fixtureFragment int

func (fixtureFragment) fragment() {}
func (f fixtureFragment) appendSQL(b *statementBuilder) error {
	if f < 0 {
		return ErrInvalid
	}
	b.WriteString("(id = ")
	b.bind(int(f))
	b.WriteByte(')')
	return nil
}

func TestSQLLexing(t *testing.T) {
	for _, tc := range []struct {
		name    string
		d       Dialect
		regions string
	}{
		{"postgres", Postgres, `'@x''@y', "@x""@y", E'\'@e', e'\'@e', $tag$ @x $tag$, $标签$ @x $标签$, $$ @y $$, /* @x /* @y */ @z */, x @> y, @@n, -- @x`},
		{"mysql", MySQL(nil), "`@x``@y`, '@x\\'@y', \"@x\\\"@y\", @@session.x, /* @x */, # @x"},
		{"sqlite", SQLite, "[? @x], `@x``@y`, 'x''@y', \"@x\", /* :x */, -- @x"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			query := "SELECT " + tc.regions + "\nWHERE id = @id OR other = @id"
			got, args, err := bindSQL(t.Context(), tc.d, query, []any{Args{"id": 42}})
			place := "?"
			want := []any{42, 42}
			if tc.d.engine == postgres {
				place = "$1"
				want = want[:1]
			}
			if err != nil || got != strings.ReplaceAll(query, "@id", place) || !reflect.DeepEqual(want, args) {
				t.Fatalf("%q %v: %v", got, args, err)
			}
		})
	}
	for _, tc := range []struct {
		d   Dialect
		sql string
	}{
		{Postgres, "SELECT $1"}, {MySQL(nil), "SELECT ?"}, {SQLite, "SELECT ?"}, {SQLite, "SELECT ?NNN"},
		{SQLite, "SELECT ?123"}, {SQLite, "SELECT :name"}, {SQLite, "SELECT $name"},
	} {
		if _, err := parseSQL(tc.d, tc.sql); !errors.Is(err, ErrInvalid) {
			t.Errorf("%q: %v", tc.sql, err)
		}
	}
}

type EmbeddedArgs struct{ ID int }
type ScanJoinPart struct{ Name string }
type TaggedArgs struct {
	EmbeddedArgs
	Value      string `db:"label"`
	Ignore     int    `db:"-"`
	unexported bool
}

func TestBindSQL(t *testing.T) {
	id := uuid.NewV7()
	options := fp.None[time.Time]()
	query := "SELECT @label, @ID, @id, @uuid, @option, @where, @items, @uuid, @where, @blob"
	values := Args{"uuid": id, "option": options, "where": fixtureFragment(5), "items": []int{6, 7}, "blob": []byte("bytes"), "unused": true}
	args := []any{values, &TaggedArgs{ID: 3, Value: "Ada"}, sql.Named("ID", 4)}
	got, bound, err := bindSQL(t.Context(), Postgres, query, args)
	want := "SELECT $1, $2, $3, $4, $5, (id = $6), $7, $8, $4, (id = $6), $9"
	if err != nil || got != want || !reflect.DeepEqual(bound, []any{"Ada", 4, 3, id, options, 5, 6, 7, []byte("bytes")}) {
		t.Fatalf("%q %v: %v", got, bound, err)
	}
	got, bound, err = bindSQL(t.Context(), SQLite, "SELECT @where, @ids, @where", []any{Args{"where": fixtureFragment(1), "ids": [2]int{2, 3}}})
	if err != nil || got != "SELECT (id = ?), ?, ?, (id = ?)" || !reflect.DeepEqual(bound, []any{1, 2, 3, 1}) {
		t.Fatalf("%q %v: %v", got, bound, err)
	}
}

func TestBindFailures(t *testing.T) {
	for _, args := range [][]any{
		{4}, {(*TaggedArgs)(nil)}, {Args{}, sql.Named("different", 4)},
		{Args{"x": 5}, Args{"x": 6}}, {sql.Named("x", 1), sql.Named("x", 2)},
		{struct {
			ID  int
			ID2 int `db:"ID"`
		}{ID: 3}},
		{struct{ Part ScanJoinPart }{}}, {struct{ *EmbeddedArgs }{}},
		{Args{"x": []int{}}}, {Args{"x": fixtureFragment(-1)}},
	} {
		if _, _, err := bindSQL(t.Context(), SQLite, "SELECT @x", args); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v: %v", args, err)
		}
	}
	if _, _, err := bindSQL(t.Context(), SQLite, "SELECT @x, @y", []any{Args{"x": fixtureFragment(1)}}); !errors.Is(err, ErrInvalid) {
		t.Error(err)
	}
}

func FuzzParse(f *testing.F) {
	for _, seed := range []string{"'@value'", "\"@a\"", "/* @a /* n */ */", "$tag$ @a $tag$", "`@a`", "[@a]", "x = @id"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, s string) {
		for _, d := range []Dialect{Postgres, SQLite, MySQL(nil)} {
			p, err := parseSQL(d, s)
			if err != nil {
				continue
			}
			values := make(Args)
			for _, n := range p.order {
				values[n] = 1
			}
			rebound, args, err := bindSQL(context.Background(), d, s, []any{values})
			if err != nil || p.sql != rebound || len(args) != len(p.order) {
				t.Fatalf("unstable plan: %q %v %v", rebound, args, err)
			}
			out := rebound
			pos := 0
			placeholders := make(map[string]string, len(p.order))
			for i, name := range p.order {
				placeholders[name] = d.placeholder(i + 1)
			}
			for _, q := range p.params {
				part := s[pos:q.start] + placeholders[q.name]
				var ok bool
				out, ok = strings.CutPrefix(out, part)
				if !ok {
					t.Fatalf("rewriting changed SQL outside parameters: %q", rebound)
				}
				pos = q.end
			}
			if out != s[pos:] {
				t.Fatalf("rewriting changed the suffix: %q", rebound)
			}
		}
	})
}
