// Package casktest gives each integration test a PostgreSQL schema of its
// own, so that the tests of many packages run side by side in one database.
//
//	func TestStore(t *testing.T) {
//		db := casktest.Open(t, "SHOP_TEST_DATABASE_URL", migrations.FS)
//		...
//	}
//
// It connects with pgx's database/sql driver, which it registers as "pgx".
// It is a module of its own so that cask does not depend on a driver.
package casktest

import (
	"context"
	"database/sql"
	"io/fs"
	"net/url"
	"os"
	"strings"
	"testing"
	"uuid"

	_ "github.com/jackc/pgx/v5/stdlib" // registers pgx
	"github.com/luminyra/cask"
)

// URL creates an empty schema in the database whose URL, such as
// postgres://user:password@host/db, is in the environment variable env. It
// returns that URL with a search_path that selects the schema, for a program
// under test that opens its own pool. The schema is dropped when the test
// ends.
//
// URL fails the test when env is not set, so that an integration suite does
// not pass without running. A suite that may be left out skips first:
//
//	if os.Getenv("SHOP_TEST_DATABASE_URL") == "" {
//		t.Skip("set SHOP_TEST_DATABASE_URL or run make integration")
//	}
func URL(t testing.TB, env string) string {
	t.Helper()
	dsn := os.Getenv(env)
	if dsn == "" {
		t.Fatalf("casktest: %s is not set: set it to the URL of a PostgreSQL database for tests", env)
	}
	base, err := url.Parse(dsn)
	if err != nil || base.Host == "" && base.Query().Get("host") == "" {
		// The parse error would quote the URL, password and all.
		t.Fatalf("casktest: %s is not a URL such as postgres://user:password@host/db", env)
	}
	root, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatalf("casktest: cannot open the database of %s", env)
	}
	t.Cleanup(func() { _ = root.Close() })
	schema := "test_" + strings.ReplaceAll(uuid.NewV7().String(), "-", "")
	if _, err := root.ExecContext(t.Context(), "CREATE SCHEMA "+schema); err != nil {
		t.Fatalf("casktest: create a schema: %v", err)
	}
	t.Cleanup(func() {
		// The test's context has ended.
		if _, err := root.ExecContext(context.Background(), "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Errorf("casktest: drop the schema: %v", err)
		}
	})
	params := base.Query()
	params.Set("search_path", schema)
	base.RawQuery = params.Encode()
	return base.String()
}

// Open returns a DB on a schema that [URL] creates, after running migrations
// in it; nil runs none. The DB is closed when the test ends. Its pool has
// cask's default limits; change them on [cask.DB.Pool], or open the URL
// yourself for a DB with a hook.
func Open(t testing.TB, env string, migrations fs.FS) *cask.DB {
	t.Helper()
	db, err := cask.Open("pgx", cask.PoolConfig{URL: URL(t, env)}, cask.Config{Dialect: cask.Postgres})
	if err != nil {
		t.Fatalf("casktest: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if migrations != nil {
		if err := db.Migrate(t.Context(), migrations); err != nil {
			t.Fatalf("casktest: %v", err)
		}
	}
	return db
}
