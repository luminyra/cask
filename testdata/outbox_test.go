//go:build integration

package cask_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "github.com/go-sql-driver/mysql"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/luminyra/cask"
	"github.com/luminyra/cask/internal/contract"
	"github.com/luminyra/dove"
	"github.com/luminyra/dove/outbox"
	_ "modernc.org/sqlite"
)

func TestIntegrationOutbox(t *testing.T) {
	for _, tc := range []struct {
		driver, env string
		dialect     cask.Dialect
		outbox      outbox.Dialect
	}{
		{"sqlite", "", cask.SQLite, outbox.SQLite},
		{"pgx", "POSTGRES_DSN", cask.Postgres, outbox.Postgres},
		{"mysql", "MYSQL_DSN", cask.MySQL(nil), outbox.MySQL},
	} {
		t.Run(tc.dialect.Name(), func(t *testing.T) {
			dsn := os.Getenv(tc.env)
			if tc.env == "" {
				dsn = "file:" + filepath.Join(t.TempDir(), "outbox.sqlite")
			}
			pool := contract.OpenDSN(t, tc.driver, dsn)
			db, err := cask.New(pool, cask.Config{Dialect: tc.dialect})
			if err != nil {
				t.Fatal(err)
			}
			box, err := outbox.New(pool, outbox.Config{Dialect: tc.outbox, Table: "cask_outbox_test"})
			if err != nil {
				t.Fatal(err)
			}
			ctx := t.Context()
			for _, table := range []string{"cask_outbox_test", "cask_outbox_test_lanes", "cask_outbox_test_dedup", "cask_outbox_business"} {
				if _, err := db.Exec(ctx, "DROP TABLE IF EXISTS "+table); err != nil {
					t.Fatal(err)
				}
			}
			schema := strings.ReplaceAll(outbox.Schema(tc.outbox), "dove_outbox", "cask_outbox_test")
			for stmt := range strings.SplitSeq(schema+"\nCREATE TABLE cask_outbox_business (id INTEGER PRIMARY KEY);", ";") {
				if stmt = strings.TrimSpace(stmt); stmt != "" {
					if _, err := db.Exec(ctx, stmt); err != nil {
						t.Fatal(err)
					}
				}
			}
			cancel := errors.New("business rollback")
			for _, commit := range []bool{false, true} {
				err := db.Tx(ctx, func(txCtx context.Context) error {
					if _, err := db.Exec(txCtx, "INSERT INTO cask_outbox_business VALUES (1)"); err != nil {
						return err
					}
					msg := dove.Message{Topic: "orders", Key: "1", Payload: []byte("accepted")}
					if err := box.Publisher(db.TxOf(txCtx)).Publish(txCtx, msg); err != nil {
						return err
					}
					if !commit {
						return cancel
					}
					return nil
				})
				want := 0
				if commit {
					if err != nil {
						t.Fatal(err)
					}
					want = 1
				} else if !errors.Is(err, cancel) {
					t.Fatalf("rollback: %v", err)
				}
				for _, table := range []string{"cask_outbox_test", "cask_outbox_business"} {
					count, err := db.Get[int](ctx, "SELECT COUNT(*) FROM "+table)
					if err != nil || count != want {
						t.Fatalf("%s count = %d, %v; want %d", table, count, err, want)
					}
				}
			}
		})
	}
}
