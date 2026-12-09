//go:build integration

package cask_test

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/luminyra/cask"
	"github.com/luminyra/cask/internal/contract"
	"github.com/luminyra/resil"
	_ "modernc.org/sqlite"
)

func TestIntegrationSQLite(t *testing.T) {
	pool := contract.OpenDSN(t, "sqlite", "file:"+filepath.Join(t.TempDir(), "test.sqlite")+"?_pragma=busy_timeout(5000)&_time_format=sqlite")
	contract.Run(t, cask.Config{Dialect: cask.SQLite}, pool)
	t.Run("replicas", func(t *testing.T) {
		contract.Replicas(t, cask.SQLite, func(t *testing.T) *sql.DB {
			return contract.OpenDSN(t, "sqlite", ":memory:")
		})
	})
}

func TestIntegrationPostgres(t *testing.T) {
	pool := contract.Open(t, "pgx", "POSTGRES_DSN")
	cfg := cask.Config{Dialect: cask.Postgres, Retry: resil.Retry{Delay: time.Millisecond}}
	contract.Run(t, cfg, pool)
	t.Run("replicas", func(t *testing.T) {
		contract.Replicas(t, cask.Postgres, func(t *testing.T) *sql.DB {
			return contract.Open(t, "pgx", "POSTGRES_DSN")
		})
	})
	t.Run("serialization-retry", func(t *testing.T) {
		db, err := cask.New(pool, cfg)
		if err != nil {
			t.Fatal(err)
		}
		contract.Retry(t, db, false)
	})
}
