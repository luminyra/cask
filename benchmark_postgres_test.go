//go:build benchpg

package cask_test

import (
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/luminyra/cask"
	"github.com/luminyra/fp"
)

// benchUser is a typical table row: an optional column, optimistic locking
// and managed timestamps.
type benchUser struct {
	ID        int64 `db:",pk"`
	Email     string
	Name      string
	Status    string
	Bio       fp.Option[string]
	Version   int64     `db:",version"`
	CreatedAt time.Time `db:",created"`
	UpdatedAt time.Time `db:",updated"`
}

type benchFilter struct {
	Status fp.Option[string]
	Name   fp.Option[string] `db:",prefix"`
}

const benchColumns = "id, email, name, status, bio, version, created_at, updated_at"

func scanBenchUser(rows *sql.Rows, u *benchUser) error {
	var bio sql.NullString
	if err := rows.Scan(&u.ID, &u.Email, &u.Name, &u.Status, &bio, &u.Version, &u.CreatedAt, &u.UpdatedAt); err != nil {
		return err
	}
	if bio.Valid {
		u.Bio = fp.Some(bio.String)
	}
	return nil
}

func benchNow() time.Time { return time.Now().UTC().Truncate(time.Microsecond) }

func openBenchPostgres(b *testing.B) (*sql.DB, *cask.Table[benchUser]) {
	b.Helper()
	dsn := os.Getenv("POSTGRES_DSN")
	if dsn == "" {
		b.Skip("set POSTGRES_DSN or run make bench-pg")
	}
	pool, err := sql.Open("pgx", dsn)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = pool.Close() })
	ctx := b.Context()
	for _, query := range []string{
		"DROP TABLE IF EXISTS cask_bench_users",
		"CREATE TABLE cask_bench_users (id BIGINT PRIMARY KEY, email TEXT NOT NULL, name TEXT NOT NULL, status TEXT NOT NULL, bio TEXT, version BIGINT NOT NULL, created_at TIMESTAMPTZ NOT NULL, updated_at TIMESTAMPTZ NOT NULL)",
		"CREATE INDEX ON cask_bench_users (status)",
	} {
		if _, err := pool.ExecContext(ctx, query); err != nil {
			b.Fatal(err)
		}
	}
	db, err := cask.New(pool, cask.Config{Dialect: cask.Postgres})
	if err != nil {
		b.Fatal(err)
	}
	users := db.Table[benchUser]("cask_bench_users")
	seed := make([]benchUser, 1000)
	for i := range seed {
		seed[i] = benchUser{ID: int64(i + 1), Email: fmt.Sprintf("u%d@example.test", i), Name: fmt.Sprintf("user %d", i), Status: []string{"active", "idle"}[i%2]}
		if i%3 == 0 {
			seed[i].Bio = fp.Some("bio")
		}
	}
	if err := users.InsertAll(ctx, seed); err != nil {
		b.Fatal(err)
	}
	return pool, users
}

// BenchmarkPostgres compares cask with handwritten database/sql code on a
// real server. Run it with make bench-pg.
func BenchmarkPostgres(b *testing.B) {
	pool, users := openBenchPostgres(b)
	ctx := b.Context()
	next := int64(1_000_000)

	b.Run("Get", func(b *testing.B) {
		b.Run("SQL", func(b *testing.B) {
			for b.Loop() {
				rows, err := pool.QueryContext(ctx, "SELECT "+benchColumns+" FROM cask_bench_users WHERE id = $1", 42)
				if err != nil {
					b.Fatal(err)
				}
				var u benchUser
				if !rows.Next() || scanBenchUser(rows, &u) != nil || rows.Next() || rows.Err() != nil {
					rows.Close()
					b.Fatal("expected one row")
				}
				rows.Close()
			}
		})
		b.Run("Cask", func(b *testing.B) {
			for b.Loop() {
				if _, err := users.Get(ctx, int64(42)); err != nil {
					b.Fatal(err)
				}
			}
		})
	})

	b.Run("Find100", func(b *testing.B) {
		b.Run("SQL", func(b *testing.B) {
			query := "SELECT " + benchColumns + ` FROM cask_bench_users WHERE status = $1 AND name LIKE $2 ESCAPE '\' ORDER BY id ASC LIMIT $3`
			for b.Loop() {
				rows, err := pool.QueryContext(ctx, query, "active", "user %", 100)
				if err != nil {
					b.Fatal(err)
				}
				list := make([]benchUser, 0)
				for rows.Next() {
					var u benchUser
					if err := scanBenchUser(rows, &u); err != nil {
						b.Fatal(err)
					}
					list = append(list, u)
				}
				if err := rows.Close(); err != nil || len(list) != 100 {
					b.Fatal(len(list), err)
				}
			}
		})
		b.Run("Cask", func(b *testing.B) {
			filter := benchFilter{Status: fp.Some("active"), Name: fp.Some("user ")}
			for b.Loop() {
				if list, err := users.Find(ctx, filter, cask.Limit(100)); err != nil || len(list) != 100 {
					b.Fatal(len(list), err)
				}
			}
		})
	})

	b.Run("Update", func(b *testing.B) {
		b.Run("SQL", func(b *testing.B) {
			var version int64
			if err := pool.QueryRowContext(ctx, "SELECT version FROM cask_bench_users WHERE id = 7").Scan(&version); err != nil {
				b.Fatal(err)
			}
			n := 0
			for b.Loop() {
				n++
				result, err := pool.ExecContext(ctx, "UPDATE cask_bench_users SET name = $1, updated_at = $2, version = version + 1 WHERE id = $3 AND version = $4",
					fmt.Sprint("name ", n), benchNow(), 7, version)
				if err != nil {
					b.Fatal(err)
				}
				if affected, err := result.RowsAffected(); err != nil || affected != 1 {
					b.Fatal("stale row", err)
				}
				version++
			}
		})
		b.Run("Cask", func(b *testing.B) {
			u, err := users.Get(ctx, int64(8))
			if err != nil {
				b.Fatal(err)
			}
			n := 0
			for b.Loop() {
				n++
				u.Name = fmt.Sprint("name ", n)
				if err := users.Update(ctx, &u, &u.Name); err != nil {
					b.Fatal(err)
				}
			}
		})
	})

	b.Run("Insert", func(b *testing.B) {
		b.Run("SQL", func(b *testing.B) {
			query := "INSERT INTO cask_bench_users (" + benchColumns + ") VALUES ($1, $2, $3, $4, $5, $6, $7, $8)"
			for b.Loop() {
				next++
				now := benchNow()
				if _, err := pool.ExecContext(ctx, query, next, "new@example.test", "new", "active", nil, 1, now, now); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run("Cask", func(b *testing.B) {
			for b.Loop() {
				next++
				if err := users.Insert(ctx, &benchUser{ID: next, Email: "new@example.test", Name: "new", Status: "active"}); err != nil {
					b.Fatal(err)
				}
			}
		})
	})

	batch := func() []benchUser {
		rows := make([]benchUser, 1000)
		for i := range rows {
			next++
			rows[i] = benchUser{ID: next, Email: "batch@example.test", Name: "batch", Status: "idle"}
		}
		return rows
	}
	b.Run("InsertAll1000", func(b *testing.B) {
		b.Run("SQL", func(b *testing.B) {
			var query strings.Builder
			query.WriteString("INSERT INTO cask_bench_users (" + benchColumns + ") VALUES ")
			for i := range 1000 {
				if i > 0 {
					query.WriteString(", ")
				}
				p := i * 8
				fmt.Fprintf(&query, "($%d, $%d, $%d, $%d, $%d, $%d, $%d, $%d)", p+1, p+2, p+3, p+4, p+5, p+6, p+7, p+8)
			}
			for b.Loop() {
				now := benchNow()
				args := make([]any, 0, 8000)
				for _, r := range batch() {
					args = append(args, r.ID, r.Email, r.Name, r.Status, r.Bio, int64(1), now, now)
				}
				if _, err := pool.ExecContext(ctx, query.String(), args...); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run("Cask", func(b *testing.B) {
			for b.Loop() {
				if err := users.InsertAll(ctx, batch()); err != nil {
					b.Fatal(err)
				}
			}
		})
	})
}
