//go:build integration

package cask_test

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/luminyra/cask"
	"github.com/luminyra/cask/internal/contract"
)

// TestIntegrationPostgresLostConnections loses every pooled connection at
// once.
// No transaction may fail for it, and none may run twice.
func TestIntegrationPostgresLostConnections(t *testing.T) {
	admin := contract.Open(t, "pgx", "POSTGRES_DSN")
	const table = "lost_connections"
	if _, err := admin.ExecContext(t.Context(), "DROP TABLE IF EXISTS "+table+"; CREATE TABLE "+table+" (n int)"); err != nil {
		t.Fatal(err)
	}
	// ready waits, on connections of its own, for the server to be back.
	ready := func(t *testing.T) {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for {
			err := admin.PingContext(t.Context())
			if err == nil {
				return
			}
			if time.Now().After(deadline) {
				t.Fatal(err)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	for _, how := range []struct {
		name string
		lose func(t *testing.T)
	}{
		{"terminated", func(t *testing.T) {
			if _, err := admin.ExecContext(t.Context(), "SELECT pg_terminate_backend(pid, 5000) FROM pg_stat_activity WHERE application_name = 'lost'"); err != nil {
				t.Fatal(err)
			}
		}},
		{"crash", func(t *testing.T) {
			// The server ends every session when one is killed, and recovers.
			_, _ = admin.ExecContext(t.Context(), "COPY (SELECT 1) TO PROGRAM 'kill -9 $PPID'")
			ready(t)
		}},
		{"restart", func(t *testing.T) {
			container := os.Getenv("POSTGRES_CONTAINER")
			if container == "" {
				t.Skip("POSTGRES_CONTAINER names no container to restart")
			}
			if out, err := exec.CommandContext(t.Context(), "docker", "restart", "-t", "10", container).CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			ready(t)
		}},
	} {
		t.Run(how.name, func(t *testing.T) {
			const conns, writers = 10, 40
			pool := unchecked(t, "lost")
			pool.SetMaxOpenConns(conns)
			pool.SetMaxIdleConns(conns)
			db, err := cask.New(pool, cask.Config{Dialect: cask.Postgres})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := admin.ExecContext(t.Context(), "TRUNCATE "+table); err != nil {
				t.Fatal(err)
			}
			fill(t, pool, conns)
			how.lose(t)
			if tx, err := pool.BeginTx(t.Context(), nil); err == nil {
				_ = tx.Rollback()
				t.Fatal("the pool has no lost connections")
			}

			var wg sync.WaitGroup
			for i := range writers {
				wg.Go(func() {
					if err := db.Tx(t.Context(), func(ctx context.Context) error {
						_, err := db.Exec(ctx, fmt.Sprintf("INSERT INTO %s VALUES (%d)", table, i))
						return err
					}); err != nil {
						t.Error(err)
					}
				})
			}
			wg.Wait()
			var rows, distinct int
			if err := admin.QueryRowContext(t.Context(), "SELECT count(*), count(DISTINCT n) FROM "+table).Scan(&rows, &distinct); err != nil {
				t.Fatal(err)
			}
			if rows != writers || distinct != writers {
				t.Errorf("%d rows of %d writers", rows, distinct)
			}
		})
	}
}

// fill opens n connections and leaves them in the pool.
func fill(t *testing.T, pool *sql.DB, n int) {
	t.Helper()
	held := make([]*sql.Conn, n)
	for i := range held {
		var err error
		if held[i], err = pool.Conn(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range held {
		_ = c.Close()
	}
}

// unchecked opens a pool that takes every connection for good, as pgx does
// for a second after each use.
func unchecked(t *testing.T, name string) *sql.DB {
	t.Helper()
	cfg, err := pgx.ParseConfig(os.Getenv("POSTGRES_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.RuntimeParams["application_name"] = name
	pool := stdlib.OpenDB(*cfg, stdlib.OptionShouldPing(func(context.Context, stdlib.ShouldPingParams) bool { return false }))
	t.Cleanup(func() { _ = pool.Close() })
	return pool
}
