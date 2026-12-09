package cask

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
)

type benchRecord struct {
	ID   int `db:",pk"`
	Name string
}

func benchDB(b *testing.B) (*DB, *Table[benchRecord]) {
	b.Helper()
	pool, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		b.Fatal(err)
	}
	pool.SetMaxOpenConns(1)
	b.Cleanup(func() { _ = pool.Close() })
	db, err := New(pool, Config{Dialect: SQLite})
	if err != nil {
		b.Fatal(err)
	}
	if _, err := db.Exec(b.Context(), "CREATE TABLE records (id INTEGER PRIMARY KEY, name TEXT NOT NULL)"); err != nil {
		b.Fatal(err)
	}
	return db, db.Table[benchRecord]("records")
}

func BenchmarkSQLite(b *testing.B) {
	b.Run("Get", func(b *testing.B) {
		db, _ := benchDB(b)
		ctx := b.Context()
		if _, err := db.Exec(ctx, "INSERT INTO records VALUES (1, 'value')"); err != nil {
			b.Fatal(err)
		}
		const query = "SELECT id, name FROM records WHERE id = ?"
		const named = "SELECT id, name FROM records WHERE id = @id"
		args := Args{"id": 1}
		b.Run("SQL", func(b *testing.B) {
			for b.Loop() {
				rows, err := db.Pool().QueryContext(ctx, query, 1)
				if err != nil {
					b.Fatal(err)
				}
				var row benchRecord
				if !rows.Next() || rows.Scan(&row.ID, &row.Name) != nil || rows.Next() || rows.Err() != nil {
					rows.Close()
					b.Fatal("expected one row")
				}
				rows.Close()
			}
		})
		b.Run("Cask", func(b *testing.B) {
			if _, err := db.Get[benchRecord](ctx, named, args); err != nil {
				b.Fatal(err)
			}
			for b.Loop() {
				if _, err := db.Get[benchRecord](ctx, named, args); err != nil {
					b.Fatal(err)
				}
			}
		})
	})
	for _, op := range []string{"List", "Find"} {
		b.Run(op, func(b *testing.B) {
			db, table := benchDB(b)
			ctx := b.Context()
			for i := 1; i <= 100; i++ {
				if err := table.Insert(ctx, &benchRecord{ID: i, Name: "value"}); err != nil {
					b.Fatal(err)
				}
			}
			query := "SELECT id, name FROM records"
			if op == "Find" {
				query += " ORDER BY id ASC"
			}
			b.Run("SQL", func(b *testing.B) {
				for b.Loop() {
					rows, err := db.Pool().QueryContext(ctx, query)
					if err != nil {
						b.Fatal(err)
					}
					list := make([]benchRecord, 0)
					var row benchRecord
					for rows.Next() {
						if err := rows.Scan(&row.ID, &row.Name); err != nil {
							rows.Close()
							b.Fatal(err)
						}
						list = append(list, row)
					}
					if err := errors.Join(rows.Err(), rows.Close()); err != nil || len(list) != 100 {
						b.Fatal(len(list), err)
					}
				}
			})
			b.Run("Cask", func(b *testing.B) {
				read := func() ([]benchRecord, error) { return db.List[benchRecord](ctx, query) }
				if op == "Find" {
					read = func() ([]benchRecord, error) { return table.Find(ctx, nil) }
				}
				for b.Loop() {
					if rows, err := read(); err != nil || len(rows) != 100 {
						b.Fatal(len(rows), err)
					}
				}
			})
		})
	}
	b.Run("Insert", func(b *testing.B) {
		for _, useCask := range []bool{false, true} {
			name := "SQL"
			if useCask {
				name = "Cask"
			}
			b.Run(name, func(b *testing.B) {
				db, table := benchDB(b)
				ctx := b.Context()
				row := benchRecord{Name: "value"}
				for b.Loop() {
					row.ID++
					var err error
					if useCask {
						err = table.Insert(ctx, &row)
					} else {
						_, err = db.Pool().ExecContext(ctx, "INSERT INTO records (id, name) VALUES (?, ?)", row.ID, row.Name)
					}
					if err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	})
	b.Run("InsertAll", func(b *testing.B) {
		for _, name := range []string{"SQL", "Loop", "Cask"} {
			b.Run(name, func(b *testing.B) {
				db, table := benchDB(b)
				ctx := b.Context()
				rows := make([]benchRecord, 1000)
				args := make([]any, 0, 2*len(rows))
				for i := range rows {
					rows[i] = benchRecord{ID: i + 1, Name: "value"}
					args = append(args, rows[i].ID, rows[i].Name)
				}
				query := "INSERT INTO records (id, name) VALUES (?, ?)" + strings.Repeat(", (?, ?)", len(rows)-1)
				write := func() error { return table.InsertAll(ctx, rows) }
				if name == "SQL" {
					write = func() error {
						tx, err := db.Pool().BeginTx(ctx, nil)
						if err != nil {
							return err
						}
						defer tx.Rollback()
						if _, err := tx.ExecContext(ctx, query, args...); err != nil {
							return err
						}
						return tx.Commit()
					}
				} else if name == "Loop" {
					write = func() error {
						return db.Tx(ctx, func(txCtx context.Context) error {
							for i := range rows {
								if err := table.Insert(txCtx, &rows[i]); err != nil {
									return err
								}
							}
							return nil
						})
					}
				}
				for b.Loop() {
					if err := write(); err != nil {
						b.Fatal(err)
					}
					b.StopTimer()
					if _, err := db.Exec(ctx, "DELETE FROM records"); err != nil {
						b.Fatal(err)
					}
					b.StartTimer()
				}
			})
		}
	})
}

func BenchmarkParameters(b *testing.B) {
	const query = "SELECT name FROM users WHERE ID IN (@ids) AND active = @active"
	ctx := b.Context()
	args := []any{Args{"ids": []int{1, 2, 3}, "active": true}}
	b.Run("Hit", func(b *testing.B) {
		if _, _, err := bindSQL(ctx, Postgres, query, args); err != nil {
			b.Fatal(err)
		}
		for b.Loop() {
			if _, _, err := bindSQL(ctx, Postgres, query, args); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("Miss", func(b *testing.B) {
		// Rotate through more templates than the cache holds. Allocate
		// and format them outside the measured part in both cases.
		queries := make([]string, 2048)
		for i := range queries {
			queries[i] = fmt.Sprintf("/* %s */ %s", strconv.Itoa(i), query)
		}
		i := 0
		for b.Loop() {
			if _, _, err := bindSQL(ctx, Postgres, queries[i], args); err != nil {
				b.Fatal(err)
			}
			i = (i + 1) % len(queries)
		}
	})
}
