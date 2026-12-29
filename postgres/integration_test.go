//go:build integration

package postgres_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/luminyra/cask"
	"github.com/luminyra/cask/casktest"
	"github.com/luminyra/cask/postgres"
)

func migrationPool(t *testing.T) (context.Context, *pgxpool.Pool) {
	t.Helper()
	if os.Getenv("POSTGRES_DSN") == "" {
		t.Skip("set POSTGRES_DSN or run make integration")
	}
	cfg, err := pgxpool.ParseConfig(casktest.URL(t, "POSTGRES_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	// A second migration must be able to borrow the same connection.
	cfg.MaxConns = 1
	// Fault injection depends on the caller's hook running on each new
	// connection, placing this test's schema before pg_catalog.
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SELECT set_config('search_path', current_setting('search_path') || ',pg_catalog', false)")
		return err
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return ctx, pool
}

func migrationSession(t *testing.T, ctx context.Context, pool *pgxpool.Pool) int {
	t.Helper()
	var pid int
	var locked bool
	if err := pool.QueryRow(ctx, `SELECT pg_backend_pid(), EXISTS (
		SELECT FROM pg_locks WHERE pid = pg_backend_pid() AND locktype = 'advisory' AND granted
	)`).Scan(&pid, &locked); err != nil {
		t.Fatal(err)
	}
	if locked {
		t.Fatalf("pooled backend %d still holds an advisory lock", pid)
	}
	return pid
}

func TestIntegrationMigratePool(t *testing.T) {
	ctx, pool := migrationPool(t)
	pid := migrationSession(t, ctx, pool)
	files := fstest.MapFS{
		"001_shop.sql": {Data: []byte("CREATE TABLE shop(id bigint PRIMARY KEY)")},
	}
	for range 2 {
		if err := postgres.MigratePool(ctx, pool, files); err != nil {
			t.Fatal(err)
		}
	}
	if got := migrationSession(t, ctx, pool); got != pid {
		t.Fatalf("migration replaced backend %d with %d", pid, got)
	}
	files["001_shop.sql"].Data = []byte("DROP TABLE shop")
	if err := postgres.MigratePool(ctx, pool, files); !errors.Is(err, cask.ErrChecksum) {
		t.Fatalf("changed migration: %v", err)
	}
	if _, err := pool.Exec(ctx, "INSERT INTO shop VALUES (1)"); err != nil {
		t.Fatalf("use pool after migration: %v", err)
	}
}

func TestIntegrationMigratePoolUnlockFailure(t *testing.T) {
	ctx, pool := migrationPool(t)
	pid := migrationSession(t, ctx, pool)
	// Report failure without releasing the real session lock.
	if _, err := pool.Exec(ctx, "CREATE FUNCTION pg_advisory_unlock(bigint) RETURNS boolean LANGUAGE SQL AS 'SELECT false'"); err != nil {
		t.Fatal(err)
	}
	files := fstest.MapFS{"001_shop.sql": {Data: []byte("CREATE TABLE shop(id bigint)")}}
	if err := postgres.MigratePool(ctx, pool, files); err == nil || !strings.Contains(err.Error(), "migration advisory lock did not succeed") {
		t.Fatalf("unlock failure: %v", err)
	}
	if got := migrationSession(t, ctx, pool); got == pid {
		t.Fatalf("reused backend %d after failed unlock", pid)
	}
	if _, err := pool.Exec(ctx, "DROP FUNCTION pg_advisory_unlock(bigint)"); err != nil {
		t.Fatal(err)
	}
	if err := postgres.MigratePool(ctx, pool, files); err != nil {
		t.Fatal(err)
	}
}

func TestIntegrationMigratePoolRollback(t *testing.T) {
	ctx, pool := migrationPool(t)
	files := fstest.MapFS{"001_shop.sql": {Data: []byte("CREATE TABLE shop(id bigint); SELECT 1/0")}}
	if err := postgres.MigratePool(ctx, pool, files); err == nil || !strings.Contains(err.Error(), "22012") {
		t.Fatalf("division by zero: %v", err)
	}
	files["001_shop.sql"].Data = []byte("CREATE TABLE shop(id bigint)")
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	if err := postgres.MigratePool(stopped, pool, files); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled migration: %v", err)
	}
	// A retry creates the table only if both the DDL and its marker rolled back.
	if err := postgres.MigratePool(ctx, pool, files); err != nil {
		t.Fatal(err)
	}
}

// TestIntegrationLostConnections ends all sessions of a pool on a real server
// just after their use, many times. The next statement must not notice, where
// it does with pgx alone.
func TestIntegrationLostConnections(t *testing.T) {
	dsn := os.Getenv("POSTGRES_DSN")
	if dsn == "" {
		t.Skip("set POSTGRES_DSN or run make integration")
	}
	admin, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	const rounds, conns = 20, 10
	failures := map[string]int{}
	for _, driver := range []string{"pgx", postgres.Driver} {
		pool, err := sql.Open(driver, dsn+"&application_name=lost")
		if err != nil {
			t.Fatal(err)
		}
		defer pool.Close()
		pool.SetMaxIdleConns(conns)
		for range rounds {
			for range 2 { // see warm
				held := make([]*sql.Conn, conns)
				for i := range held {
					if held[i], err = pool.Conn(t.Context()); err != nil {
						t.Fatal(err)
					}
				}
				for _, c := range held {
					_ = c.Close()
				}
			}
			if _, err := admin.ExecContext(t.Context(), "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE application_name = 'lost'"); err != nil {
				t.Fatal(err)
			}
			for left := 1; left > 0; {
				if err := admin.QueryRowContext(t.Context(), "SELECT count(*) FROM pg_stat_activity WHERE application_name = 'lost'").Scan(&left); err != nil {
					t.Fatal(err)
				}
			}
			// The end of the last connection may be on its way.
			time.Sleep(20 * time.Millisecond)
			if _, err := pool.ExecContext(t.Context(), "SELECT 1"); err != nil {
				failures[driver]++
			}
		}
	}
	if failures["pgx"] == 0 || failures[postgres.Driver] != 0 {
		t.Errorf("failures of %d rounds: %v", rounds, failures)
	}
}
