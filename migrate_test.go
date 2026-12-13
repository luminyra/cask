package cask

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
)

func migrationFiles(files map[string]string) fstest.MapFS {
	out := make(fstest.MapFS, len(files))
	for name, sql := range files {
		out[name] = &fstest.MapFile{Data: []byte(sql)}
	}
	return out
}

func TestMigrationFiles(t *testing.T) {
	input := migrationFiles(map[string]string{
		"12_more.sql": "SELECT 2;",
		"2_start.sql": "-- cask:no-transaction\r\nSELECT 1;\r\n",
		"README":      "instructions", "nested/1_skip.sql": "SELECT 3;",
	})
	got, err := Migrations(input)
	sum := sha256.Sum256(input["2_start.sql"].Data)
	if err != nil || len(got) != 2 || got[0] != (Migration{Version: 2, Name: "2_start.sql", Checksum: fmt.Sprintf("%x", sum), NoTx: true}) || got[1].Version != 12 {
		t.Fatalf("%+v, %v", got, err)
	}
	for _, files := range []fs.FS{
		migrationFiles(map[string]string{"bad-name.sql": "SELECT 1;"}),
		migrationFiles(map[string]string{"999999999999999999999999_a.sql": "SELECT 1;"}),
		migrationFiles(map[string]string{"001_a.sql": "SELECT 1;", "1_b.sql": "SELECT 2;"}),
		migrationFiles(map[string]string{"1_empty.sql": "  \n"}), nil,
		migrationFiles(map[string]string{".": "file, not a directory"}),
	} {
		if _, err := Migrations(files); !errors.Is(err, ErrInvalid) {
			t.Error(err)
		}
	}
	for _, d := range []Dialect{Postgres, SQLite, MySQL(nil)} {
		sql := "-- comment; only\nSELECT 'one;two'; /* other; comment */ SELECT \"three;four\";"
		stmts := splitMigration(d, sql)
		if len(stmts) != 2 || strings.Join(stmts, " ") != "-- comment; only\nSELECT 'one;two' /* other; comment */ SELECT \"three;four\"" {
			t.Fatalf("%s: %q", d.Name(), stmts)
		}
	}
	if statements := splitMigration(Postgres, "-- comment only"); len(statements) != 0 {
		t.Fatal(statements)
	}
	if statements := splitMigration(Postgres, "SELECT $$a;b$$; SELECT 2"); len(statements) != 2 {
		t.Fatal(statements)
	}
}

func TestMigrateSQLite(t *testing.T) {
	ctx := t.Context()
	var migrations []string
	var locks int
	db := sqliteDB(t, Config{Hook: func(ctx context.Context, s Statement) (context.Context, func(error)) {
		switch s.Op {
		case "migrate":
			migrations = append(migrations, s.SQL)
		case "lock":
			locks++
		}
		return ctx, func(error) {}
	}})
	fixtures := os.DirFS("testdata/migrations")
	if err := db.Migrate(ctx, fixtures); err != nil {
		t.Fatal(err)
	}
	if names, err := db.List[string](ctx, "SELECT name FROM changes ORDER BY rowid"); err != nil || !reflect.DeepEqual(names, []string{"one", "two;three", "four"}) {
		t.Fatal(names, err)
	}
	if len(migrations) != 2 || locks == 0 {
		t.Fatal(migrations, locks)
	}
	if err := db.Migrate(ctx, fixtures); err != nil || len(migrations) != 2 {
		t.Fatal(migrations, err)
	}
	if err := db.Tx(ctx, func(ctx context.Context) error { return db.Migrate(ctx, fixtures) }); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	if err := db.Migrate(db.OnReplica(ctx), fixtures); !errors.Is(err, ErrReadOnly) {
		t.Fatal(err)
	}
	files := make(fstest.MapFS)
	for _, name := range []string{"1_create.sql", "3_add.sql"} {
		data, err := fs.ReadFile(fixtures, name)
		if err != nil {
			t.Fatal(err)
		}
		files[name] = &fstest.MapFile{Data: data}
	}
	files["2_late.sql"] = &fstest.MapFile{Data: []byte("SELECT 4")}
	if err := db.Migrate(ctx, files); !errors.Is(err, ErrOutOfOrder) {
		t.Fatal(err)
	}
	delete(files, "2_late.sql")
	old := files["3_add.sql"]
	delete(files, "3_add.sql")
	// An older release lacks the newest file: it starts unless strict.
	if err := db.Migrate(ctx, files); err != nil {
		t.Fatal("older release:", err)
	}
	strict, err := New(db.Pool(), Config{Dialect: SQLite, StrictMigrations: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := strict.Migrate(ctx, files); !errors.Is(err, ErrChecksum) {
		t.Fatal(err)
	}
	// A file missing below the newest one was deleted.
	files["3_add.sql"] = old
	first := files["1_create.sql"]
	delete(files, "1_create.sql")
	if err := db.Migrate(ctx, files); !errors.Is(err, ErrChecksum) || !strings.Contains(err.Error(), "1_create.sql") {
		t.Fatal(err)
	}
	files["1_create.sql"] = first
	delete(files, "3_add.sql")
	files["3_renamed.sql"] = old
	if err := db.Migrate(ctx, files); !errors.Is(err, ErrChecksum) || !strings.Contains(err.Error(), "3_renamed.sql") {
		t.Fatalf("renamed migration: %v", err)
	}
	delete(files, "3_renamed.sql")
	files["3_add.sql"] = &fstest.MapFile{Data: []byte("SELECT 5")}
	if err := db.Migrate(ctx, files); !errors.Is(err, ErrChecksum) {
		t.Fatal(err)
	}
	files["3_add.sql"] = old
	files["4_failure.sql"] = &fstest.MapFile{Data: []byte("INSERT INTO changes VALUES ('rolled back'); INSERT INTO missing VALUES (7);")}
	if err := db.Migrate(ctx, files); err == nil {
		t.Fatal("bad migration succeeded")
	}
	if n, err := db.Get[int](ctx, "SELECT count(*) FROM changes"); n != 3 || err != nil {
		t.Fatal("transactional migration was not rolled back", n, err)
	}
	files["4_failure.sql"] = &fstest.MapFile{Data: []byte("-- cask:no-transaction\nINSERT INTO changes VALUES ('committed'); INSERT INTO missing VALUES (7);")}
	if err := db.Migrate(ctx, files); err == nil || errors.Is(err, ErrDirty) {
		t.Fatal(err)
	}
	if n, err := db.Get[int](ctx, "SELECT count(*) FROM changes"); n != 4 || err != nil {
		t.Fatal(n, err)
	}
	if err := db.Migrate(ctx, files); !errors.Is(err, ErrDirty) || !strings.Contains(err.Error(), "4_failure.sql") {
		t.Fatal(err)
	}
}

func TestSQLiteMigrationHookPanicReleasesLock(t *testing.T) {
	fail := true
	db := sqliteDB(t, Config{Hook: func(ctx context.Context, stmt Statement) (context.Context, func(error)) {
		if stmt.Op == "lock" && fail {
			return ctx, func(error) { panic("lock hook failure") }
		}
		return ctx, nil
	}})
	files := os.DirFS("testdata/migrations")
	func() {
		defer func() {
			if got := recover(); got != "lock hook failure" {
				t.Errorf("panic = %v, want lock hook failure", got)
			}
		}()
		_ = db.Migrate(t.Context(), files)
	}()
	fail = false
	if err := db.Migrate(t.Context(), files); err != nil {
		t.Fatalf("migrate again after panic: %v", err)
	}
}

func TestConcurrentSQLiteMigrations(t *testing.T) {
	ctx := t.Context()
	pool, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "migrations.db")+"?_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	pool.SetMaxOpenConns(4)
	files := migrationFiles(map[string]string{"1_sql.sql": "CREATE TABLE marks(n INTEGER); INSERT INTO marks VALUES (1);", "2_sql.sql": "INSERT INTO marks VALUES (2);"})
	var group sync.WaitGroup
	for range 4 {
		group.Go(func() {
			db, err := New(pool, Config{Dialect: SQLite})
			if err == nil {
				err = db.Migrate(ctx, files)
			}
			if err != nil {
				t.Error(err)
			}
		})
	}
	group.Wait()
	var n int
	if err := pool.QueryRowContext(ctx, "SELECT SUM(n) FROM marks").Scan(&n); err != nil || n != 3 {
		t.Fatal(n, err)
	}
}

// The same newer migrations are reported once per process, however often
// Migrate meets them.
func TestMigrateWarnsOnceAboutNewerMigrations(t *testing.T) {
	var buf strings.Builder
	var mu sync.Mutex
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(writerFunc(func(p []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return buf.Write(p)
	}), nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	ctx := t.Context()
	db := sqliteDB(t, Config{})
	newer := migrationFiles(map[string]string{"1_warn_once.sql": "SELECT 1;", "2_warn_once_newer.sql": "SELECT 2;", "3_warn_once_newest.sql": "SELECT 3;"})
	if err := db.Migrate(ctx, newer); err != nil {
		t.Fatal(err)
	}
	older := migrationFiles(map[string]string{"1_warn_once.sql": "SELECT 1;"})
	for range 3 {
		if err := db.Migrate(ctx, older); err != nil {
			t.Fatal(err)
		}
	}
	other := sqliteDB(t, Config{})
	if err := other.Migrate(ctx, newer); err != nil {
		t.Fatal(err)
	}
	if err := other.Migrate(ctx, older); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if n := strings.Count(buf.String(), "newer than the migration files"); n != 1 || !strings.Contains(buf.String(), "2_warn_once_newer.sql 3_warn_once_newest.sql") {
		t.Fatalf("%d warnings:\n%s", n, buf.String())
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }
