//go:build integration

package postgres_test

import (
	"database/sql"
	"os"
	"testing"
	"time"

	"github.com/luminyra/cask/postgres"
)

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
