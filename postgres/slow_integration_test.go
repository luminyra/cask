//go:build integration

package postgres

import (
	"context"
	"database/sql"
	"net"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

// slow is a socket whose writes return late, after the server's answer. pgx
// reads meanwhile, in the background, first the answer and then on, while the
// connection is in the pool.
type slow struct{ *net.TCPConn }

func (c slow) Write(b []byte) (int, error) {
	defer time.Sleep(30 * time.Millisecond)
	return c.TCPConn.Write(b)
}

func TestIntegrationSlowWrites(t *testing.T) {
	dsn := os.Getenv("POSTGRES_DSN")
	if dsn == "" {
		t.Skip("set POSTGRES_DSN or run make integration")
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := (&net.Dialer{}).DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return slow{c.(*net.TCPConn)}, nil
	}
	pool := sql.OpenDB(connector{stdlib.GetConnector(*cfg, stdlib.OptionShouldPing(shouldPing))})
	pool.SetMaxOpenConns(1)
	done := make(chan error, 1)
	go func() {
		for range 20 {
			if _, err := pool.ExecContext(t.Context(), "SELECT 1"); err != nil {
				done <- err
				return
			}
		}
		done <- pool.Close()
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("a statement waits for the read of the one before")
	}
}
