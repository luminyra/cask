package cask

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"
	"testing/fstest"
	"time"
)

type driverStep struct {
	prefix string
	result driver.Result
	rows   *scriptRows
	err    error
	check  func([]driver.NamedValue)
}

type scriptRows struct {
	names  []string
	values [][]driver.Value
	err    error
}

func (r *scriptRows) Columns() []string { return r.names }
func (r *scriptRows) Close() error      { return nil }
func (r *scriptRows) Next(dest []driver.Value) error {
	if len(r.values) > 0 {
		copy(dest, r.values[0])
		r.values = r.values[1:]
		return nil
	}
	if r.err != nil {
		return r.err
	}
	return io.EOF
}

type scriptConn struct {
	t     *testing.T
	steps []driverStep
}

func (s *scriptConn) Connect(context.Context) (driver.Conn, error) { return s, nil }
func (*scriptConn) Driver() driver.Driver                          { return nil }
func (*scriptConn) Close() error                                   { return nil }
func (*scriptConn) Prepare(string) (driver.Stmt, error)            { return nil, fmt.Errorf("unexpected prepare") }

func (s *scriptConn) next(sql string, args []driver.NamedValue) driverStep {
	s.t.Helper()
	if len(s.steps) == 0 || !strings.HasPrefix(sql, s.steps[0].prefix) {
		s.t.Errorf("unexpected driver statement %q; remaining steps: %+v", sql, s.steps)
		return driverStep{err: errors.New("unexpected database call")}
	}
	step := s.steps[0]
	s.steps = s.steps[1:]
	if step.check != nil {
		step.check(args)
	}
	return step
}
func (s *scriptConn) ExecContext(_ context.Context, sql string, args []driver.NamedValue) (driver.Result, error) {
	step := s.next(sql, args)
	if step.err == nil && step.result == nil {
		step.result = driver.RowsAffected(1)
	}
	return step.result, step.err
}
func (s *scriptConn) QueryContext(_ context.Context, sql string, args []driver.NamedValue) (driver.Rows, error) {
	step := s.next(sql, args)
	return step.rows, step.err
}
func (s *scriptConn) Begin() (driver.Tx, error) {
	if err := s.next("begin", nil).err; err != nil {
		return nil, err
	}
	return s, nil
}
func (s *scriptConn) Commit() error   { return s.next("commit", nil).err }
func (s *scriptConn) Rollback() error { return s.next("rollback", nil).err }

func scriptDB(t *testing.T, cfg Config, steps ...driverStep) *DB {
	t.Helper()
	conn := &scriptConn{t: t, steps: steps}
	pool := sql.OpenDB(conn)
	pool.SetMaxOpenConns(1)
	t.Cleanup(func() {
		_ = pool.Close()
		if len(conn.steps) != 0 {
			t.Errorf("unused driver steps: %+v", conn.steps)
		}
	})
	db, err := New(pool, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func oneDriverRow(values ...driver.Value) *scriptRows {
	return &scriptRows{names: make([]string, len(values)), values: [][]driver.Value{values}}
}

func TestMigrationConnectionLifetime(t *testing.T) {
	failure := errors.New("DDL failed")
	scripts := fstest.MapFS{"1_add.sql": {Data: []byte("SELECT 1; SELECT 2;")}}
	for _, tc := range []struct {
		name    string
		dialect Dialect
		want    error
		steps   []driverStep
		hooks   string
	}{
		{"postgres completes and unlocks", Postgres, nil, []driverStep{
			{prefix: "SELECT pg_try_advisory_lock", rows: oneDriverRow(false)},
			{prefix: "SELECT pg_try_advisory_lock", rows: oneDriverRow(true), check: func(args []driver.NamedValue) {
				if len(args) != 1 || args[0].Value != migrationLockKey {
					t.Errorf("advisory key = %v", args)
				}
			}},
			{prefix: "CREATE TABLE"}, {prefix: "SELECT version", rows: &scriptRows{}},
			{prefix: "begin"}, {prefix: "SELECT 1; SELECT 2;"}, {prefix: "INSERT INTO cask_migrations"}, {prefix: "commit"},
			{prefix: "SELECT pg_advisory_unlock", rows: oneDriverRow(true)},
		}, "lock,begin,commit,migrate,lock"},
		{"postgres rollback and failed unlock", Postgres, failure, []driverStep{
			{prefix: "SELECT pg_try_advisory_lock", rows: oneDriverRow(true)}, {prefix: "CREATE TABLE"}, {prefix: "SELECT version", rows: &scriptRows{}},
			{prefix: "begin"}, {prefix: "SELECT 1;", err: failure}, {prefix: "rollback"},
			{prefix: "SELECT pg_advisory_unlock", rows: oneDriverRow(false)},
		}, "lock,begin,rollback,migrate,lock"},
		{"mysql reserves history before DDL", MySQL(nil), nil, []driverStep{
			{prefix: "SELECT GET_LOCK", rows: oneDriverRow(int64(1)), check: func(args []driver.NamedValue) {
				if len(args) != 1 || args[0].Value != float64(20) {
					t.Errorf("lock deadline = %v", args)
				}
			}},
			{prefix: "CREATE TABLE"}, {prefix: "SELECT version", rows: &scriptRows{}},
			{prefix: "INSERT INTO cask_migrations", check: func(args []driver.NamedValue) {
				if len(args) != 5 || args[4].Value != nil {
					t.Errorf("migration reservation = %v", args)
				}
			}}, {prefix: "SELECT 1"}, {prefix: "SELECT 2"}, {prefix: "UPDATE cask_migrations"},
			{prefix: "SELECT RELEASE_LOCK", rows: oneDriverRow(int64(1))},
		}, "lock,migrate,lock"},
		{"mysql lock refuses a connection", MySQL(nil), errLockRefused, []driverStep{
			{prefix: "SELECT GET_LOCK", rows: oneDriverRow(nil)},
		}, "lock"},
		{"postgres metadata error unlocks", Postgres, failure, []driverStep{
			{prefix: "SELECT pg_try_advisory_lock", rows: oneDriverRow(true)}, {prefix: "CREATE TABLE", err: failure},
			{prefix: "SELECT pg_advisory_unlock", rows: oneDriverRow(true)},
		}, "lock,lock"},
		{"postgres begin error unlocks", Postgres, failure, []driverStep{
			{prefix: "SELECT pg_try_advisory_lock", rows: oneDriverRow(true)}, {prefix: "CREATE TABLE"}, {prefix: "SELECT version", rows: &scriptRows{}},
			{prefix: "begin", err: failure}, {prefix: "SELECT pg_advisory_unlock", rows: oneDriverRow(true)},
		}, "lock,begin,migrate,lock"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var hooks []string
			db := scriptDB(t, Config{Dialect: tc.dialect, Hook: func(ctx context.Context, stmt Statement) (context.Context, func(error)) {
				return ctx, func(error) { hooks = append(hooks, stmt.Op) }
			}}, tc.steps...)
			ctx := t.Context()
			if tc.name == "mysql reserves history before DDL" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 20*time.Second)
				defer cancel()
			}
			err := db.Migrate(ctx, scripts)
			if tc.want == errLockRefused {
				if err == nil || !strings.Contains(err.Error(), tc.want.Error()) {
					t.Fatalf("Migrate = %v", err)
				}
			} else if !errors.Is(err, tc.want) {
				t.Fatalf("Migrate = %v, want %v", err, tc.want)
			}
			if strings.Join(hooks, ",") != tc.hooks {
				t.Fatalf("finished hooks = %v, want %s", hooks, tc.hooks)
			}
		})
	}
}

var errLockRefused = errors.New("migration advisory lock did not succeed")

type generatedResult struct {
	id  int64
	err error
}

func (r generatedResult) LastInsertId() (int64, error) { return r.id, r.err }
func (r generatedResult) RowsAffected() (int64, error) { return 1, r.err }

func TestMySQLGeneratedRows(t *testing.T) {
	failure := errors.New("driver rejected call")
	db := scriptDB(t, Config{Dialect: MySQL(nil)},
		driverStep{prefix: "INSERT", result: generatedResult{id: 7}},
		driverStep{prefix: "INSERT", result: generatedResult{id: 300}},
		driverStep{prefix: "INSERT", result: generatedResult{err: failure}},
		driverStep{prefix: "begin"}, driverStep{prefix: "INSERT", result: generatedResult{id: 8}},
		driverStep{prefix: "SELECT `id`, `slug`", rows: oneDriverRow(int64(8), "hello")}, driverStep{prefix: "commit"},
		driverStep{prefix: "begin"}, driverStep{prefix: "INSERT", err: failure}, driverStep{prefix: "rollback"},
		driverStep{prefix: "begin"}, driverStep{prefix: "INSERT", result: generatedResult{err: failure}}, driverStep{prefix: "rollback"},
		driverStep{prefix: "begin"}, driverStep{prefix: "INSERT"}, driverStep{prefix: "rollback"},
		driverStep{prefix: "begin"}, driverStep{prefix: "INSERT", result: generatedResult{id: 9}},
		driverStep{prefix: "SELECT `id`, `slug`", rows: oneDriverRow(int64(9), "world")}, driverStep{prefix: "commit"},
		driverStep{prefix: "begin"}, driverStep{prefix: "INSERT", err: failure}, driverStep{prefix: "rollback"},
		driverStep{prefix: "begin"}, driverStep{prefix: "INSERT", result: generatedResult{err: failure}}, driverStep{prefix: "rollback"},
		driverStep{prefix: "DELETE", result: generatedResult{err: failure}},
	)
	ctx := t.Context()
	type idOnly struct {
		ID   uint8 `db:",pk,auto"`
		Name string
	}
	ids := db.Table[idOnly]("users")
	row := idOnly{Name: "first"}
	if err := ids.Insert(ctx, &row); err != nil || row.ID != 7 {
		t.Fatal(row, err)
	}
	if err := ids.Insert(ctx, &row); !errors.Is(err, ErrInvalid) || row.ID != 7 {
		t.Fatal(row, err)
	}
	if err := ids.Insert(ctx, &row); !errors.Is(err, failure) || row.ID != 7 {
		t.Fatal(row, err)
	}
	type withSlug struct {
		ID   int `db:",pk,auto"`
		Name string
		Slug string `db:",auto"`
	}
	users := db.Table[withSlug]("users")
	user := withSlug{Name: "name"}
	if err := users.Insert(ctx, &user); err != nil || user.ID != 8 || user.Slug != "hello" {
		t.Fatal(user, err)
	}
	for range 2 {
		if err := users.Insert(ctx, &user); !errors.Is(err, failure) || user.ID != 8 {
			t.Fatal(user, err)
		}
	}
	type generatedKey struct {
		ID   string `db:",pk,auto"`
		Name string
	}
	if err := db.Table[generatedKey]("users").Insert(ctx, &generatedKey{}); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if err := users.Upsert(ctx, &user); err != nil || user.ID != 9 || user.Slug != "world" {
		t.Fatal(user, err)
	}
	for range 2 {
		if err := users.Upsert(ctx, &user); !errors.Is(err, failure) || user.ID != 9 {
			t.Fatal(user, err)
		}
	}
	if err := users.Delete(ctx, 9); !errors.Is(err, failure) {
		t.Fatal(err)
	}
}

func TestMySQLUnchangedUpdate(t *testing.T) {
	db := scriptDB(t, Config{Dialect: MySQL(nil)},
		driverStep{prefix: "UPDATE", result: driver.RowsAffected(0)},
		driverStep{prefix: "SELECT 1", rows: oneDriverRow(int64(1))},
		driverStep{prefix: "UPDATE", result: driver.RowsAffected(0)},
		driverStep{prefix: "SELECT 1", rows: &scriptRows{names: []string{"1"}}},
	)
	type plain struct {
		ID   int `db:",pk"`
		Body string
	}
	table := db.Table[plain]("notes")
	if err := table.Update(t.Context(), &plain{ID: 1, Body: "same"}); err != nil {
		t.Fatalf("unchanged row: %v", err)
	}
	if err := table.Update(t.Context(), &plain{ID: 2, Body: "same"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing row: %v", err)
	}
}

func TestBatchKeyNormalizesTimes(t *testing.T) {
	db := scriptDB(t, Config{Dialect: Postgres})
	type sample struct {
		Device string    `db:",pk"`
		At     time.Time `db:",pk"`
	}
	table := db.Table[sample]("samples")
	at := time.Date(2026, 12, 9, 12, 0, 0, 123456789, time.UTC)
	sent := sample{"a", at}
	stored := sample{"a", at.Truncate(time.Microsecond).In(time.FixedZone("UTC+8", 8*60*60))}
	want, err := table.batchKey(reflect.ValueOf(sent), table.pk)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := table.batchKey(reflect.ValueOf(stored), table.pk); err != nil || got != want {
		t.Fatalf("stored key %s, %v; want %s", got, err, want)
	}
}
