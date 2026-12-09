//go:build integration

package mysql_test

import (
	"database/sql"
	"testing"

	"github.com/luminyra/cask"
	"github.com/luminyra/cask/internal/contract"
	"github.com/luminyra/cask/mysql"
)

func TestIntegrationMySQL(t *testing.T) {
	pool := contract.Open(t, "mysql", "MYSQL_DSN")
	cfg := cask.Config{Dialect: mysql.Dialect}
	contract.Run(t, cfg, pool)
	t.Run("replicas", func(t *testing.T) {
		contract.Replicas(t, mysql.Dialect, func(t *testing.T) *sql.DB {
			return contract.Open(t, "mysql", "MYSQL_DSN")
		})
	})
	t.Run("deadlock-retry", func(t *testing.T) {
		db, err := cask.New(pool, cfg)
		if err != nil {
			t.Fatal(err)
		}
		contract.Retry(t, db, true)
	})
}
